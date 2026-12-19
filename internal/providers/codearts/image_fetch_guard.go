package codearts

import (
	"context"
	"crypto/tls"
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

// imageLookupIPAddr resolves hostnames for dial/CONNECT checks. Tests replace it.
var imageLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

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
	addrs, err := imageLookupIPAddr(lookupCtx, host)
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
// allowImageDialTarget validates a dial address that may be either an IP or a
// hostname. Hostnames are resolved and every answer must be public; the caller
// still dials the original address (required for SOCKS/socks5h).
func allowImageDialTarget(ctx context.Context, address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return checkImageDialAddress(address)
	}
	_, err = pickPublicImageIP(ctx, host)
	return err
}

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

// pickPublicImageIP returns one validated public address for host, or an error
// when any resolved address is non-public (same rule as checkImageHost).
func pickPublicImageIP(ctx context.Context, host string) (net.IP, error) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return nil, fmt.Errorf("image url host is required")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicImageIP(ip) {
			return nil, fmt.Errorf("image host %s is not a public address", host)
		}
		return ip, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, imageDNSLookupLimit)
	defer cancel()
	addrs, err := imageLookupIPAddr(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("image host %s could not be resolved", host)
	}
	var picked net.IP
	for _, addr := range addrs {
		if !isPublicImageIP(addr.IP) {
			return nil, fmt.Errorf("image host %s resolves to a non-public address", host)
		}
		if picked == nil {
			picked = addr.IP
		}
	}
	return picked, nil
}

// pinImageRequest rewrites req.URL to a concrete public IP so an HTTP proxy
// CONNECT cannot follow a later DNS rebinding. The original hostname stays in
// req.Host and TLS ServerName for certificate verification.
func pinImageRequest(ctx context.Context, req *http.Request, tr *http.Transport, allowPrivate bool) error {
	if req == nil || req.URL == nil || allowPrivate {
		return nil
	}
	hostname := req.URL.Hostname()
	if hostname == "" {
		return fmt.Errorf("image url host is required")
	}
	ip, err := pickPublicImageIP(ctx, hostname)
	if err != nil {
		return err
	}
	port := req.URL.Port()
	if port == "" {
		if strings.EqualFold(req.URL.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	if req.Host == "" {
		if req.URL.Port() == "" {
			req.Host = hostname
		} else {
			req.Host = net.JoinHostPort(hostname, req.URL.Port())
		}
	}
	req.URL.Host = net.JoinHostPort(ip.String(), port)
	if tr != nil && strings.EqualFold(req.URL.Scheme, "https") {
		cfg := tr.TLSClientConfig
		if cfg == nil {
			cfg = &tls.Config{}
		} else {
			cfg = cfg.Clone()
		}
		cfg.ServerName = hostname
		tr.TLSClientConfig = cfg
	}
	return nil
}

// imageFetchClient returns a client for one guarded image download.
//
// The base client's transport is cloned (never mutated) so the dial check only
// applies to this fetch; the caller closes the clone's idle connections when
// the download finishes. Ambient HTTP(S)_PROXY is ignored so dial Control can
// see the destination. An explicit Transport.Proxy keeps the proxy path, but
// the request URL is IP-pinned so CONNECT cannot rebind to a private target.
// When DialContext is already set (SOCKS), the dial guard wraps it instead of
// replacing it.
func imageFetchClient(ctx context.Context, base *http.Client, req *http.Request, allowPrivate bool) (*http.Client, func()) {
	cleanup := func() {}
	if base == nil {
		return nil, cleanup
	}
	client := *base
	raw := transport.UnwrapRoundTripper(base.Transport)
	tr, ok := raw.(*http.Transport)
	var cloned *http.Transport
	if ok && tr != nil {
		cloned = tr.Clone()
		cleanup = cloned.CloseIdleConnections
	}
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
		if cloned != nil {
			if err := pinImageRequest(ctx, next, cloned, allowPrivate); err != nil {
				return fmt.Errorf("image redirect rejected: %w", err)
			}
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
	if cloned == nil {
		return &client, cleanup
	}
	prevDial := cloned.DialContext
	// Untrusted image URLs must dial the destination so Control can refuse
	// DNS-rebinding to private/metadata IPs. Ambient HTTP(S)_PROXY would
	// dial the proxy instead and skip that check; only an explicit
	// Transport.Proxy (operator account/global proxy) may keep the proxy path.
	if cloned.Proxy == nil {
		cloned.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	proxyURL, err := cloned.Proxy(req)
	useHTTPProxy := err != nil || proxyURL != nil
	if useHTTPProxy {
		if err := pinImageRequest(ctx, req, cloned, allowPrivate); err != nil {
			client.Transport = roundTripError(err)
			return &client, cleanup
		}
		client.Transport = cloned
		return &client, cleanup
	}
	if !allowPrivate {
		if prevDial != nil {
			cloned.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
				// SOCKS dialers receive hostnames; resolve+validate then dial the
				// original address so socks5h can keep remote DNS.
				if err := allowImageDialTarget(ctx, address); err != nil {
					return nil, err
				}
				return prevDial(ctx, network, address)
			}
		} else {
			dialer := &net.Dialer{Timeout: imageDialTimeout, KeepAlive: 30 * time.Second}
			dialer.Control = func(_, address string, _ syscall.RawConn) error {
				// Control runs after the dialer resolved the host to an IP.
				return checkImageDialAddress(address)
			}
			cloned.DialContext = dialer.DialContext
		}
	}
	client.Transport = cloned
	return &client, cleanup
}

func roundTripError(err error) http.RoundTripper {
	return imageFetchRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, err })
}

type imageFetchRoundTripFunc func(*http.Request) (*http.Response, error)

func (f imageFetchRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
