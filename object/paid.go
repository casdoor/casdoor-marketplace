package object

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// PaidDownload records who downloaded a file of a paid integration, by the license they sent
type PaidDownload struct {
	Id            int64  `xorm:"pk autoincr" json:"id"`
	CreatedTime   string `xorm:"varchar(100) index" json:"createdTime"`
	LicenseId     string `xorm:"varchar(100) index" json:"licenseId"`
	Licensee      string `xorm:"varchar(200)" json:"licensee"`
	IntegrationId string `xorm:"varchar(100) index" json:"integrationId"`
	Version       string `xorm:"varchar(50)" json:"version"`
	Path          string `xorm:"varchar(200)" json:"path"`
	ClientIp      string `xorm:"varchar(100)" json:"clientIp"`
}

func AddPaidDownload(license *License, id string, version string, path string, clientIp string) {
	if engine == nil {
		return
	}
	_, _ = engine.Insert(&PaidDownload{
		CreatedTime:   time.Now().Format(time.RFC3339),
		LicenseId:     license.Id,
		Licensee:      license.Licensee,
		IntegrationId: id,
		Version:       version,
		Path:          path,
		ClientIp:      clientIp,
	})
}

// GetIntegrationEdition returns the edition an integration needs, "" for a free one
func GetIntegrationEdition(id string) (string, error) {
	integration := &Integration{}
	existed, err := engine.ID(id).Cols("edition").Get(integration)
	if err != nil || !existed {
		return "", err
	}
	return integration.Edition, nil
}

// The checksums of the files written for a license are kept, by the checksum of the stored bundle (which has the
// checksum of its module) and the license: paid-index.json computed them for every version of every paid integration
// on each request, reading and hashing all the modules, which took 22 to 27 seconds, and a Casdoor's Marketplace page
// waited for it (2026-12-27)
var (
	watermarkedShaMutex sync.Mutex
	watermarkedShaCache = map[string]string{}
)

func getWatermarkedBundleSha256(id string, version string, license *License) (string, error) {
	stored := &IntegrationFile{}
	existed, err := engine.ID([]interface{}{id, version, "bundle.json"}).Cols("sha256").Get(stored)
	if err != nil || !existed {
		return "", err
	}
	return getWatermarkedBundleSha256ByStored(id, version, stored.Sha256, license)
}

// getStoredBundleSha256s reads the checksums of the stored bundles of the integrations in one query: the server of
// marketplace.casdoor.com reads a database in another country, a query for each version took 5 seconds in all
func getStoredBundleSha256s(ids []string) (map[string]string, error) {
	res := map[string]string{}
	if len(ids) == 0 {
		return res, nil
	}
	var files []*IntegrationFile
	err := engine.Cols("integration_id", "version", "path", "sha256").In("integration_id", ids).And("path = ?", "bundle.json").Find(&files)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		res[file.IntegrationId+"\x00"+file.Version] = file.Sha256
	}
	return res, nil
}

func getWatermarkedBundleSha256ByStored(id string, version string, storedSha256 string, license *License) (string, error) {
	key := strings.Join([]string{id, version, storedSha256, license.Id, license.Licensee, license.Edition}, "\x00")
	watermarkedShaMutex.Lock()
	sha, ok := watermarkedShaCache[key]
	watermarkedShaMutex.Unlock()
	if ok {
		return sha, nil
	}

	// what a new license needs is kept by the stored bundle too, its content and the state of its module, so the first
	// paid-index.json of a license is computed in memory: read again for each license it took 28 seconds
	entry, err := getStoredBundle(id, version, storedSha256)
	if err != nil || entry == nil {
		return "", err
	}
	bundle, err := watermarkBundleWith(entry.content, license, func(module string) (string, bool, error) {
		entry.mutex.Lock()
		state, ok := entry.moduleStates[module]
		entry.mutex.Unlock()
		if !ok {
			var found bool
			state, found, err = getModuleHashState(id, version, module)
			if err != nil || !found {
				return "", false, err
			}
			entry.mutex.Lock()
			entry.moduleStates[module] = state
			entry.mutex.Unlock()
		}
		sha, err := getWatermarkedWasmSha256FromState(state, license)
		return sha, err == nil, err
	})
	if err != nil {
		return "", err
	}
	sha = sha256Hex(bundle)
	if storedSha256 != "" {
		watermarkedShaMutex.Lock()
		watermarkedShaCache[key] = sha
		watermarkedShaMutex.Unlock()
	}
	return sha, nil
}

// WarmPaidIndex reads the modules of the paid integrations once when the server starts, so the first licensed Casdoor
// to open its Marketplace after a restart does not wait for them: read from the database in another country, they
// took 44 seconds (2026-12-27)
func WarmPaidIndex() {
	_, err := GetPaidIndex(&License{Id: "warm-up", Edition: "Enterprise"})
	if err != nil {
		fmt.Printf("WarmPaidIndex() error: %s\n", err.Error())
	}
}

type storedBundle struct {
	content      []byte
	mutex        sync.Mutex
	moduleStates map[string][]byte
}

var (
	storedBundleMutex sync.Mutex
	storedBundleCache = map[string]*storedBundle{}
)

// getStoredBundle returns the stored bundle of a version, kept by its checksum
func getStoredBundle(id string, version string, storedSha256 string) (*storedBundle, error) {
	key := strings.Join([]string{id, version, storedSha256}, "\x00")
	storedBundleMutex.Lock()
	entry, ok := storedBundleCache[key]
	storedBundleMutex.Unlock()
	if ok {
		return entry, nil
	}

	file, err := GetIntegrationFile(id, version, "bundle.json")
	if err != nil || file == nil {
		return nil, err
	}
	entry = &storedBundle{content: file.Content, moduleStates: map[string][]byte{}}
	if storedSha256 != "" {
		storedBundleMutex.Lock()
		storedBundleCache[key] = entry
		storedBundleMutex.Unlock()
	}
	return entry, nil
}
