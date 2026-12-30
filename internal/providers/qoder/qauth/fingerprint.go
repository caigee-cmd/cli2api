package qauth

import (
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// DefaultCosyVersion matches Qoder desktop 0.6.12's bundled worker
// (1.2.2-hotfix.2). QD_COSY_VERSION overrides it.
const DefaultCosyVersion = "1.2.2-hotfix.2"

// CosyVersion is the default protocol version. Live requests use
// CosyVersionValue so QD_COSY_VERSION applies.
const CosyVersion = DefaultCosyVersion

// CosyUserAgent is the default undici fingerprint. Live requests use
// CosyUserAgentValue so QD_COSY_UA applies.
const CosyUserAgent = "undici"

// DesktopCosyVersion is the Cosy-Version the official desktop app sends on
// campaign / check-in requests (hub desktop 0.4.8). Distinct from the worker
// runtime version used on chat.
const DesktopCosyVersion = "0.4.8"

// CosyMachineOS mirrors qodercli's `${arch}_${platform}` value for a Linux
// x86_64 host, which is how cli2api is deployed.
const CosyMachineOS = "x86_64_linux"

// CosyClientIP is the link-local address official qodercli puts in
// cosy-clientip on outbound COSY requests.
const CosyClientIP = "169.254.198.161"

// applyCosyBusinessHeaders adds the business / scene / client-ip headers
// qodercli sends on every COSY request.
func applyCosyBusinessHeaders(h http.Header) {
	profile := currentCosyProfile()
	h.Set("cosy-business-product", profile.businessProduct)
	h.Set("cosy-business-type", "agent")
	h.Set("cosy-scene", profile.scene)
	if profile.cli {
		h.Set("cosy-clientip", CosyClientIP)
	}
}

// UserAgent returns the COSY reasoning User-Agent. Official qodercli does not
// set UA itself; its Bun fetch supplies "Bun/1.4.4". Edition no longer splits
// the UA. Region is accepted for call-site compatibility.
func UserAgent(region *RegionConfig) string {
	_ = region
	return CosyUserAgentValue()
}

// UserAgentForURL returns the COSY User-Agent for a request URL.
func UserAgentForURL(rawURL string) string {
	_ = rawURL
	return CosyUserAgentValue()
}

// regionForURL infers the edition from a request URL's host.
func regionForURL(rawURL string) *RegionConfig {
	if u, err := url.Parse(rawURL); err == nil {
		host := strings.ToLower(u.Hostname())
		if host == "qoder.sh" || strings.HasSuffix(host, ".qoder.sh") {
			return Global
		}
	}
	return CN
}

// MachineHostname derives a stable, header-safe hostname for an account so
// every request from one account looks like one machine, and different
// accounts look like different machines.
func MachineHostname(uid string) string {
	if uid == "" {
		uid = "anonymous"
	}
	sum := md5.Sum([]byte("hostname:" + uid))
	return "DESKTOP-" + strings.ToUpper(hex.EncodeToString(sum[:])[:7])
}

// applyClientFingerprint sets the Bun User-Agent, always sends
// cosy-machineos, and on inference SSE requests only also sends
// cosy-machinehostname.
func applyClientFingerprint(h http.Header, rawURL, uid string, inferSSE bool) {
	_ = rawURL
	h.Set("user-agent", CosyUserAgentValue())
	h.Set("cosy-machineos", CosyMachineOS)
	if inferSSE {
		h.Set("cosy-machinehostname", MachineHostname(uid))
	}
}

// cosyProfile is the live desktop/cli request profile. QD_COSY_PROFILE=cli
// (or legacy) restores the old CLI headers; the default is the desktop app
// profile from Qoder 0.6.12. Values are read per call so tests and operators
// can switch without a restart.
type cosyProfile struct {
	version         string
	userAgent       string
	cli             bool
	clientType      string
	dataPolicy      string
	businessProduct string
	scene           string
	sessionType     string
}

func currentCosyProfile() cosyProfile {
	profile := cosyProfile{
		version:         DefaultCosyVersion,
		userAgent:       "undici",
		clientType:      "10",
		dataPolicy:      "disagree",
		businessProduct: "app",
		scene:           "app",
		sessionType:     "app",
	}
	if v := strings.TrimSpace(os.Getenv("QD_COSY_VERSION")); v != "" {
		profile.version = v
	}
	if v := strings.TrimSpace(os.Getenv("QD_COSY_UA")); v != "" {
		profile.userAgent = v
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("QD_COSY_PROFILE"))) {
	case "cli", "legacy":
		profile.cli = true
		profile.clientType = "5"
		profile.dataPolicy = "agree"
		profile.businessProduct = "cli"
		profile.scene = "assistant"
		profile.sessionType = "qodercli"
	}
	if v := strings.TrimSpace(os.Getenv("QD_COSY_CLIENTTYPE")); v != "" {
		profile.clientType = v
	}
	return profile
}

// CosyVersionValue is the protocol version after QD_COSY_VERSION.
func CosyVersionValue() string { return currentCosyProfile().version }

// CosyUserAgentValue is the User-Agent after QD_COSY_UA.
func CosyUserAgentValue() string { return currentCosyProfile().userAgent }

// CosyProfileCLI reports the CLI fallback profile.
func CosyProfileCLI() bool { return currentCosyProfile().cli }

// CosyClientType is Cosy-ClientType for the active profile.
func CosyClientType() string { return currentCosyProfile().clientType }

// CosyDataPolicy is Cosy-Data-Policy for the active profile.
func CosyDataPolicy() string { return currentCosyProfile().dataPolicy }

// CosyBusinessProduct is Cosy-Business-Product for the active profile.
func CosyBusinessProduct() string { return currentCosyProfile().businessProduct }

// CosyScene is Cosy-Scene for the active profile.
func CosyScene() string { return currentCosyProfile().scene }

// CosySessionType is the chat body session_type for the active profile.
func CosySessionType() string { return currentCosyProfile().sessionType }
