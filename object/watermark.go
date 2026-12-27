package object

import (
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
)

// The files of a paid integration carry the license they were downloaded with: bundle.json gets a "license" field,
// and a module gets a WebAssembly custom section, so a copy that leaks tells whose it was. The checksums of the
// index and of action.json follow the written files.

const watermarkSectionName = "casdoor.license"

func appendUleb128(b []byte, v uint32) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			c |= 0x80
		}
		b = append(b, c)
		if v == 0 {
			return b
		}
	}
}

func getWatermarkPayload(license *License) []byte {
	payload, _ := json.Marshal(map[string]string{"id": license.Id, "licensee": license.Licensee, "edition": license.Edition})
	return payload
}

// getWatermarkSection is the custom section appended to a module for the license
func getWatermarkSection(license *License) []byte {
	payload := getWatermarkPayload(license)
	content := appendUleb128(nil, uint32(len(watermarkSectionName)))
	content = append(content, watermarkSectionName...)
	content = append(content, payload...)

	res := []byte{0}
	res = appendUleb128(res, uint32(len(content)))
	return append(res, content...)
}

// watermarkWasm appends a custom section, which runtimes ignore
func watermarkWasm(module []byte, license *License) []byte {
	section := getWatermarkSection(license)
	res := make([]byte, 0, len(module)+len(section))
	res = append(res, module...)
	return append(res, section...)
}

// the SHA-256 state after the bytes of a module, by the module's stored checksum: the checksum of the module written
// for a license only hashes the section on top of it, without reading the module again
var (
	moduleHashMutex sync.Mutex
	moduleHashCache = map[string][]byte{}
)

// getModuleHashState returns the SHA-256 state after the bytes of a module, cached by its stored checksum
func getModuleHashState(id string, version string, path string) ([]byte, bool, error) {
	stored := &IntegrationFile{}
	existed, err := engine.ID([]interface{}{id, version, path}).Cols("sha256").Get(stored)
	if err != nil || !existed {
		return nil, false, err
	}
	key := strings.Join([]string{id, version, path, stored.Sha256}, "\x00")
	moduleHashMutex.Lock()
	state, ok := moduleHashCache[key]
	moduleHashMutex.Unlock()
	if ok {
		return state, true, nil
	}

	file, err := GetIntegrationFile(id, version, path)
	if err != nil || file == nil {
		return nil, false, err
	}
	h := sha256.New()
	h.Write(file.Content)
	state, err = h.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return nil, false, err
	}
	if stored.Sha256 != "" {
		moduleHashMutex.Lock()
		moduleHashCache[key] = state
		moduleHashMutex.Unlock()
	}
	return state, true, nil
}

// getWatermarkedWasmSha256FromState hashes the section of the license on top of the state of the module
func getWatermarkedWasmSha256FromState(state []byte, license *License) (string, error) {
	h := sha256.New()
	err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(state)
	if err != nil {
		return "", err
	}
	h.Write(getWatermarkSection(license))
	return hex.EncodeToString(h.Sum(nil)), nil
}

func getWatermarkedWasmSha256(id string, version string, path string, license *License) (string, bool, error) {
	state, found, err := getModuleHashState(id, version, path)
	if err != nil || !found {
		return "", false, err
	}
	sha, err := getWatermarkedWasmSha256FromState(state, license)
	return sha, err == nil, err
}

func sha256Hex(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// watermarkBundle writes the license into bundle.json and the checksum of the written module into its action.json
func watermarkBundle(id string, version string, bundle []byte, license *License) ([]byte, error) {
	return watermarkBundleWith(bundle, license, func(module string) (string, bool, error) {
		return getWatermarkedWasmSha256(id, version, module, license)
	})
}

// watermarkBundleWith is watermarkBundle with the checksum of the written module given by moduleSha256
func watermarkBundleWith(bundle []byte, license *License, moduleSha256 func(module string) (string, bool, error)) ([]byte, error) {
	var doc map[string]json.RawMessage
	err := json.Unmarshal(bundle, &doc)
	if err != nil {
		return nil, err
	}

	var files map[string]json.RawMessage
	if raw, ok := doc["files"]; ok {
		err = json.Unmarshal(raw, &files)
		if err != nil {
			return nil, err
		}
	}
	if raw, ok := files["action.json"]; ok {
		var action map[string]interface{}
		err = json.Unmarshal(raw, &action)
		if err != nil {
			return nil, err
		}
		if module, ok := action["module"].(string); ok && module != "" && !strings.ContainsAny(module, "/\\") {
			sha, found, err := moduleSha256(module)
			if err != nil {
				return nil, err
			}
			if found {
				action["sha256"] = sha
				files["action.json"], err = json.Marshal(action)
				if err != nil {
					return nil, err
				}
				doc["files"], err = json.Marshal(files)
				if err != nil {
					return nil, err
				}
			}
		}
	}

	doc["license"], err = json.Marshal(map[string]string{"id": license.Id, "licensee": license.Licensee})
	if err != nil {
		return nil, err
	}
	return json.Marshal(doc)
}

// WatermarkFile returns the content of a file of a paid integration as written for the license
func WatermarkFile(id string, version string, path string, content []byte, license *License) ([]byte, error) {
	switch {
	case path == "bundle.json":
		return watermarkBundle(id, version, content, license)
	case strings.HasSuffix(path, ".wasm"):
		return watermarkWasm(content, license), nil
	default:
		return content, nil
	}
}
