package trae

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/versionfeed"
)

const catalogVersionChannel = "trae"

func init() {
	// The public update feed mixes the international IDE and TraeWork build
	// lines, so no automatic source is registered. Operators can pin both the
	// marketing version and internal code without a rebuild when the gateway
	// moves ahead: CLI2API_TRAE_VERSION / CLI2API_TRAE_CODE.
	versionfeed.Register(catalogVersionChannel, IdeVersion, nil, versionfeed.WithCode(IdeVersionCode))
}

func clientUA() string { return UserAgent }

func SetOAuthHeaders(header http.Header) {
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "application/json")
	header.Set("User-Agent", clientUA())
}

func SetUgHeaders(header http.Header, credential Credential) {
	header.Set("Content-Type", "application/json")
	header.Set("Accept", "application/json")
	header.Set("User-Agent", clientUA())
	if credential.AccessToken != "" {
		header.Set("Authorization", "Cloud-IDE-JWT "+credential.AccessToken)
	}
	header.Set("X-User-Region", "CN")
	if deviceID := ugDeviceID(credential.DeviceID); deviceID != "" {
		header.Set("X-Device-Id", deviceID)
	}
}

// ugDeviceID normalises the stored device id for the UG endpoints. The checkin
// backend keys its per-device daily limit on X-Device-Id and is picky about the
// shape: a bare hex id is rejected with 9074, so hex ids get the aha- prefix the
// IDE client uses; but a *numeric* id (the shape current logins issue) must be
// sent bare — "aha-<digits>" is itself rejected with 9074.
func ugDeviceID(deviceID string) string {
	trimmed := strings.TrimSpace(deviceID)
	if trimmed == "" || strings.HasPrefix(trimmed, "aha-") {
		return trimmed
	}
	if isAllDigits(trimmed) {
		return trimmed
	}
	return "aha-" + trimmed
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func SetSOLOHeaders(header http.Header, credential Credential, stream bool) {
	header.Set("Content-Type", "application/json")
	if stream {
		header.Set("Accept", "text/event-stream")
	} else {
		header.Set("Accept", "application/json")
	}
	header.Set("User-Agent", clientUA())
	if credential.AccessToken != "" {
		header.Set("Authorization", "Cloud-IDE-JWT "+credential.AccessToken)
		header.Set("X-Cloudide-Token", credential.AccessToken)
		header.Set("X-Ide-Token", credential.AccessToken)
	}
	if credential.UID != "" {
		header.Set("X-Uid", credential.UID)
	}
	header.Set("X-App-Id", AppID)
	header.Set("X-App-Version", "default")
	header.Set("X-Ide-Version", IdeVersion)
	header.Set("X-Ide-Version-Code", IdeVersionCode)
	header.Set("X-App-Version-Code", IdeVersionCode)
	header.Set("X-Ide-Version-Type", "stable")
	header.Set("X-Device-Type", "windows")
	header.Set("X-OS-Version", OSVersion)
	header.Set("X-Device-Brand", DeviceBrand)
	header.Set("Request-Traffic-Type", "prod")
	deviceID, machineID := cnChatDevice(credential)
	if machineID != "" {
		header.Set("X-Machine-Id", machineID)
	}
	if deviceID != "" {
		header.Set("X-Device-Id", deviceID)
	}
	if pub := strings.TrimSpace(resolvedDevicePublicKey(credential)); pub != "" {
		header.Set("X-Device-Public-Key", pub)
	}
}

func SetChatHeaders(header http.Header, credential Credential) {
	SetSOLOHeaders(header, credential, true)
}

func SetCatalogHeaders(header http.Header, credential Credential) {
	SetSOLOHeaders(header, credential, false)
	// Catalog-only pin/override; chat headers keep the tested constants. The
	// UA must move with X-Ide-Version or upstream sees a mixed client identity.
	if v := versionfeed.Get(catalogVersionChannel); v != "" {
		header.Set("X-Ide-Version", v)
		header.Set("User-Agent", "Trae/"+v)
	}
	if code := versionfeed.Code(catalogVersionChannel); code != "" {
		header.Set("X-Ide-Version-Code", code)
		header.Set("X-App-Version-Code", code)
	}
}

var (
	cnDeviceDigits = regexp.MustCompile(`^[0-9]{15}$`)
	cnMachineHex   = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// cnChatDevice normalizes Trae CN chat headers to a 15-digit device id and a
// 64-hex machine id. Values that already match are kept; anything else is
// hashed with the account uid so the pair stays stable. This does not touch
// ugDeviceID, which still adds the aha- prefix for non-numeric check-in ids.
func cnChatDevice(credential Credential) (string, string) {
	uid := strings.TrimSpace(credential.UID)
	deviceID := strings.TrimSpace(credential.DeviceID)
	if !cnDeviceDigits.MatchString(deviceID) {
		sum := sha256.Sum256([]byte("trae-cn-device\x00" + deviceID + "\x00" + uid))
		number := new(big.Int).SetBytes(sum[:15])
		span := big.NewInt(900000000000000)
		number.Mod(number, span)
		number.Add(number, big.NewInt(100000000000000))
		deviceID = fmt.Sprintf("%015d", number.Int64())
	}
	machineID := strings.TrimSpace(credential.MachineID)
	if !cnMachineHex.MatchString(machineID) {
		sum := sha256.Sum256([]byte("trae-cn-machine\x00" + machineID + "\x00" + uid))
		machineID = hex.EncodeToString(sum[:])
	}
	return deviceID, machineID
}
