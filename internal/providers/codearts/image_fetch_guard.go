package codearts

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

// Remote image URLs arrive inside client chat requests, so they are untrusted
// input: without checks a crafted request could make the gateway fetch
// loopback admin ports, RFC1918 hosts or the cloud metadata endpoint. The
// guard below validates scheme/host, every redirect hop, every resolved IP at
// pre-flight and the concrete IP actually dialed (covers DNS rebinding).
//
// Operators whose attachments legitimately live on a LAN host can opt out with
// CLI2API_IMAGE_FETCH_ALLOW_PRIVATE=1. Admin-configured upstreams and proxies
// are not affected by this guard.
const (
	imageFetchAllowPrivateEnv = "CLI2API_IMAGE_FETCH_ALLOW_PRIVATE"

	imageMaxRedirects   = 3
	imageDialTimeout    = 15 * time.Second
	imageDNSLookupLimit = 5 * time.Second
)

func imageFetchAllowsPrivateHosts() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(imageFetchAllowPrivateEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// validateImageFetchURL accepts only absolute http(s) URLs with a host and no
// embedded credentials.
func validateImageFetchURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Host == "" || parsed.Hostname() == "" {
		return nil, fmt.Errorf("image url must be an absolute http or https URL")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("image url must not carry credentials")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return nil, fmt.Errorf("image url must be an http or https URL")
	}
	return parsed, nil
}

// isPublicImageIP reports whether ip is a globally routable unicast address.
// Loopback, RFC1918/ULA, CGNAT, link-local (including 169.254.169.254 cloud
// metadata), documentation/benchmark ranges, multicast and reserved space are
// all rejected.
func isPublicImageIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0: // 0.0.0.0/8 "this network"
			return false
		case v4[0] == 10: // RFC1918
			return false
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // 100.64.0.0/10 CGNAT
			return false
		case v4[0] == 127: // loopback
			return false
		case v4[0] == 169 && v4[1] == 254: // link-local + cloud metadata
			return false
		case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31: // RFC1918
			return false
		case v4[0] == 192 && v4[1] == 168: // RFC1918
			return false
		case v4[0] == 192 && v4[1] == 0 && (v4[2] == 0 || v4[2] == 2): // 192.0.0.0/24, TEST-NET-1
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
	// Documentation range 2001:db8::/32.
	if len(ip) == net.IPv6len && ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return true
}

// checkImageHost verifies the hostname (or IP literal) before any request is
// sent. Every resolved address must be public so a mixed public/private DNS
// answer cannot be used to steer a later dial or a proxy CONNECT at a private
// target.
func checkImageHost(ctx context.Context, host string, allowPrivate bool) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return fmt.Errorf("image url host is required")
	}
	if allowPrivate {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicImageIP(ip) {
			return fmt.Errorf("image host %s is not a public address", host)
		}
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, imageDNSLookupLimit)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return fmt.Errorf("image host %s could not be resolved", host)
	}
	for _, addr := range addrs {
		if !isPublicImageIP(addr.IP) {
			return fmt.Errorf("image host %s resolves to a non-public address", host)
		}
	}
	return nil
}

// checkImageDialAddress validates the concrete IP:port handed to the dialer.
// The kernel-resolved address is what actually gets connected, so checking it
// here closes the DNS-rebinding window between pre-flight lookup and dial.
func checkImageDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return fmt.Errorf("image dial address %q is not an IP address", address)
	}
	if !isPublicImageIP(ip) {
		return fmt.Errorf("image host resolves to a non-public address %s", ip.String())
	}
	return nil
}

// imageFetchClient returns a client for one guarded image download.
//
// The base client's transport is cloned (never mutated) so the dial check only
// applies to this fetch; the caller closes the clone's idle connections when
// the download finishes. When the account/global proxy applies, the dialer
// reaches the (operator-configured) proxy rather than the image host, so the
// pre-flight check on every resolved address is the enforcement point.
func imageFetchClient(ctx context.Context, base *http.Client, req *http.Request, allowPrivate bool) (*http.Client, func()) {
	cleanup := func() {}
	if base == nil {
		return nil, cleanup
	}
	client := *base
	checkRedirect := func(next *http.Request, via []*http.Request) error {
		if len(via) > imageMaxRedirects {
			return fmt.Errorf("image download exceeded %d redirects", imageMaxRedirects)
		}
		if _, err := validateImageFetchURL(next.URL.String()); err != nil {
			return fmt.Errorf("image redirect rejected: %w", err)
		}
		if err := checkImageHost(ctx, next.URL.Hostname(), allowPrivate); err != nil {
			return fmt.Errorf("image redirect rejected: %w", err)
		}
		return nil
	}
	prevRedirect := base.CheckRedirect
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if prevRedirect != nil {
			if err := prevRedirect(next, via); err != nil {
				return err
			}
		}
		return checkRedirect(next, via)
	}
	raw := transport.UnwrapRoundTripper(base.Transport)
	tr, ok := raw.(*http.Transport)
	if !ok || tr == nil {
		return &client, cleanup
	}
	cloned := tr.Clone()
	cleanup = cloned.CloseIdleConnections
	// Untrusted image URLs must dial the destination so Control can refuse
	// DNS-rebinding to private/metadata IPs. Ambient HTTP(S)_PROXY would
	// dial the proxy instead and skip that check; only an explicit
	// Transport.Proxy (operator account/global proxy) may keep the proxy path.
	if cloned.Proxy == nil {
		cloned.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	proxyURL, err := cloned.Proxy(req)
	if err != nil || proxyURL != nil {
		// Explicit operator proxy: pre-flight host checks are the enforcement.
		client.Transport = cloned
		return &client, cleanup
	}
	if !allowPrivate {
		dialer := &net.Dialer{Timeout: imageDialTimeout, KeepAlive: 30 * time.Second}
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			return checkImageDialAddress(address)
		}
		cloned.DialContext = dialer.DialContext
	}
	client.Transport = cloned
	return &client, cleanup
}
