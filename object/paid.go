package object

import (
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
	key := strings.Join([]string{id, version, stored.Sha256, license.Id, license.Licensee, license.Edition}, "\x00")
	watermarkedShaMutex.Lock()
	sha, ok := watermarkedShaCache[key]
	watermarkedShaMutex.Unlock()
	if ok {
		return sha, nil
	}

	file, err := GetIntegrationFile(id, version, "bundle.json")
	if err != nil || file == nil {
		return "", err
	}
	bundle, err := watermarkBundle(id, version, file.Content, license)
	if err != nil {
		return "", err
	}
	sha = sha256Hex(bundle)
	if stored.Sha256 != "" {
		watermarkedShaMutex.Lock()
		watermarkedShaCache[key] = sha
		watermarkedShaMutex.Unlock()
	}
	return sha, nil
}
