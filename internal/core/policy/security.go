package policy

import (
	"fmt"
	"net"
	"os"
	"strings"
)

// Shared HTTP policy values live here so the gateway, console, and provider
// guards read one contract instead of maintaining near-identical copies.
const (
	GatewayMaxBodyBytes      int64 = 64 << 20
	GatewayCORSAllowOrigin         = "*"
	GatewayCORSAllowMethods        = "GET, POST, OPTIONS"
	GatewayCORSAllowHeaders        = "Authorization, Content-Type, X-API-Key, X-Requested-With"
	GatewayCORSMaxAge              = "600"
	GatewayCORSExposeHeaders       = "X-Request-Id, X-Trace-Id, X-Qoder-Account, X-CLI2API-Account, X-CLI2API-Provider, X-Qoder-Error-Kind, X-CLI2API-Error-Source, X-CLI2API-Rectified"

	UINosniffOptions        = "nosniff"
	UIFrameOptions          = "DENY"
	UIReferrerPolicy        = "no-referrer"
	UIContentSecurityPolicy = "default-src 'self' blob:; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; worker-src 'self' blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'"

	UsageFetchAllowPrivateEnv = "CLI2API_USAGE_FETCH_ALLOW_PRIVATE"
	ImageFetchAllowPrivateEnv = "CLI2API_IMAGE_FETCH_ALLOW_PRIVATE"
)

func normalizePolicyHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func IsLoopbackHost(host string) bool {
	host = normalizePolicyHost(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func IsMetadataHost(host string) bool {
	host = normalizePolicyHost(host)
	return host == "metadata.google.internal" || strings.HasSuffix(host, ".metadata.google.internal")
}

// IsSharedIPv4 reports RFC 6598 carrier-grade NAT (100.64.0.0/10).
func IsSharedIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

// IsPublicIP reports whether ip is globally routable unicast. The table is
// shared by provider credential validation, usage-script fetches, image fetches,
// and cloud dial guards so a new endpoint cannot silently use a weaker rule.
func IsPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // this network
			return false
		case v4[0] == 10: // RFC1918
			return false
		case IsSharedIPv4(v4): // RFC6598 CGNAT
			return false
		case v4[0] == 127: // loopback
			return false
		case v4[0] == 169 && v4[1] == 254: // link-local + cloud metadata
			return false
		case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31: // RFC1918
			return false
		case v4[0] == 192 && v4[1] == 168: // RFC1918
			return false
		case v4[0] == 192 && v4[1] == 0 && (v4[2] == 0 || v4[2] == 2): // special + TEST-NET-1
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // benchmarking
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100: // TEST-NET-2
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113: // TEST-NET-3
			return false
		case v4[0] >= 224: // multicast, reserved, broadcast
			return false
		}
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// IPv6 documentation prefix 2001:db8::/32.
	if len(ip) == net.IPv6len && ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return true
}

func IsLANBlockedIP(ip net.IP) bool {
	return ip == nil || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

// ValidatePublicHost is the common credential override guard for cloud
// providers. It rejects localhost, cloud metadata names, and non-public IP
// literals. Hostnames still require dial-time resolution checks.
func ValidatePublicHost(host, subject string) error {
	host = normalizePolicyHost(host)
	subject = strings.TrimSpace(subject)
	if subject == "" {
		subject = "endpoint"
	}
	if host == "" {
		return fmt.Errorf("%s host is required", subject)
	}
	if IsLoopbackHost(host) {
		return fmt.Errorf("%s must not target loopback hosts", subject)
	}
	if IsMetadataHost(host) {
		return fmt.Errorf("%s must not target cloud metadata", subject)
	}
	if ip := net.ParseIP(host); ip != nil && !IsPublicIP(ip) {
		return fmt.Errorf("%s must not target loopback, private, link-local, multicast, or unspecified addresses", subject)
	}
	return nil
}

// ValidateLANHost is for admin-configured LAN endpoints: loopback and RFC1918
// stay reachable, while metadata, link-local, multicast, and unspecified
// targets remain blocked.
func ValidateLANHost(host, subject string) error {
	host = normalizePolicyHost(host)
	subject = strings.TrimSpace(subject)
	if subject == "" {
		subject = "endpoint"
	}
	if host == "" {
		return fmt.Errorf("%s host is required", subject)
	}
	if IsMetadataHost(host) {
		return fmt.Errorf("%s must not target cloud metadata", subject)
	}
	if ip := net.ParseIP(host); ip != nil && IsLANBlockedIP(ip) {
		return fmt.Errorf("%s must not target link-local, multicast, or unspecified addresses", subject)
	}
	return nil
}

// EnvEnabled parses common boolean environment switches consistently.
func EnvEnabled(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}
