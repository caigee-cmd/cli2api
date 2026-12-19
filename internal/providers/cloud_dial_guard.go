package providers

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

const cloudDialDNSLookupLimit = 5 * time.Second

// cloudLookupIPAddr resolves hostnames for dial/CONNECT checks. Tests replace it.
var cloudLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

// CloudDialGuardExempt lets package tests drive httptest on loopback without
// the public-IP dial pin. Production must leave this false. atomic so dial-guard
// tests can toggle it without racing ApplyCloudDialGuard on other goroutines.
var CloudDialGuardExempt atomic.Bool

// ApplyCloudDialGuard wraps client with a public-IP dial/CONNECT pin unless
// CloudDialGuardExempt is set. Nil clients are returned unchanged.
func ApplyCloudDialGuard(client *http.Client) *http.Client {
	if client == nil || CloudDialGuardExempt.Load() {
		return client
	}
	return WithCloudDialGuard(client)
}

// WithCloudDialGuard rejects dials to non-public addresses so a hostname that
// resolves (or rebinds) to loopback / private / link-local / CGNAT / metadata
// cannot receive cloud Authorization or refresh tokens. Unlike the custom
// LAN dial guard, RFC1918 and loopback are blocked.
//
// Direct and SOCKS paths wrap DialContext. HTTP(S) forward proxies dial the
// proxy instead of the upstream, so each RoundTrip IP-pins the request URL
// (CONNECT cannot rebind) while keeping Host / TLS SNI on the original host.
func WithCloudDialGuard(base *http.Client) *http.Client {
	if base == nil {
		return http.DefaultClient
	}
	client := *base
	raw := transport.UnwrapRoundTripper(base.Transport)
	tr, ok := raw.(*http.Transport)
	if !ok || tr == nil {
		return &client
	}
	cloned := tr.Clone()
	// HTTP(S) forward proxies dial the proxy hop, not the upstream. Destination
	// SSRF is enforced by CONNECT IP-pin; do not wrap DialContext or a local
	// proxy like 127.0.0.1:7890 is mis-classified as a blocked cloud destination.
	if usesHTTPForwardProxy(cloned.Proxy) {
		client.Transport = &cloudPinningRT{base: cloned}
		return &client
	}
	prevDial := cloned.DialContext
	if prevDial != nil {
		cloned.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			// SOCKS dialers receive hostnames; resolve+validate then dial the
			// original address so socks5h can keep remote DNS.
			if err := allowCloudDialTarget(ctx, address); err != nil {
				return nil, err
			}
			return prevDial(ctx, network, address)
		}
	} else {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			// Control runs after the dialer resolved the host to an IP.
			return checkCloudDialAddress(address)
		}
		cloned.DialContext = dialer.DialContext
	}
	client.Transport = cloned
	return &client
}

func usesHTTPForwardProxy(proxy func(*http.Request) (*url.URL, error)) bool {
	if proxy == nil {
		return false
	}
	probe, err := http.NewRequest(http.MethodGet, "https://example.invalid/", nil)
	if err != nil {
		return true
	}
	u, err := proxy(probe)
	return err != nil || u != nil
}

type cloudPinningRT struct {
	base *http.Transport
}

func (p *cloudPinningRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if p == nil || p.base == nil {
		return nil, fmt.Errorf("cloud dial transport is nil")
	}
	if err := pinCloudRequest(req.Context(), req, p.base); err != nil {
		return nil, err
	}
	return p.base.RoundTrip(req)
}

func pinCloudRequest(ctx context.Context, req *http.Request, tr *http.Transport) error {
	if req == nil || req.URL == nil {
		return nil
	}
	hostname := req.URL.Hostname()
	if hostname == "" {
		return fmt.Errorf("cloud endpoint host is required")
	}
	ip, err := pickCloudDialIP(ctx, hostname)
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

func pickCloudDialIP(ctx context.Context, host string) (net.IP, error) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return nil, fmt.Errorf("cloud endpoint host is required")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, fmt.Errorf("cloud dial to localhost is blocked")
	}
	if host == "metadata.google.internal" || strings.HasSuffix(host, ".metadata.google.internal") {
		return nil, fmt.Errorf("cloud dial to metadata host is blocked")
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := checkCloudDialIP(ip); err != nil {
			return nil, err
		}
		return ip, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, cloudDialDNSLookupLimit)
	defer cancel()
	addrs, err := cloudLookupIPAddr(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("cloud endpoint host %s could not be resolved", host)
	}
	var picked net.IP
	for _, addr := range addrs {
		if err := checkCloudDialIP(addr.IP); err != nil {
			return nil, fmt.Errorf("cloud endpoint host %s resolves to a blocked address: %w", host, err)
		}
		if picked == nil {
			picked = addr.IP
		}
	}
	return picked, nil
}

func checkCloudDialIP(ip net.IP) error {
	if ip == nil {
		return fmt.Errorf("cloud dial address is not an IP address")
	}
	if !isPublicCloudDialIP(ip) {
		return fmt.Errorf("cloud dial to %s is blocked", ip.String())
	}
	return nil
}

// allowCloudDialTarget validates a dial address that may be either an IP or a
// hostname. Hostnames are resolved and every answer must be public; the caller
// still dials the original address (required for SOCKS/socks5h).
func allowCloudDialTarget(ctx context.Context, address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return checkCloudDialIP(ip)
	}
	_, err = pickCloudDialIP(ctx, host)
	return err
}

func checkCloudDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return fmt.Errorf("cloud dial address %q is not an IP address", address)
	}
	return checkCloudDialIP(ip)
}

// isPublicCloudDialIP mirrors the cloud rejectOverrideHost policy at dial time,
// including CGNAT and common documentation / benchmarking ranges.
func isPublicCloudDialIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		switch {
		case ip4.IsLoopback(), ip4.IsPrivate(), ip4.IsLinkLocalUnicast(), ip4.IsLinkLocalMulticast(),
			ip4.IsMulticast(), ip4.IsUnspecified():
			return false
		case ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127: // RFC 6598 CGNAT
			return false
		case ip4[0] == 0:
			return false
		case ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 0: // RFC 6890
			return false
		case ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 2: // TEST-NET-1
			return false
		case ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19): // benchmarking
			return false
		case ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100: // TEST-NET-2
			return false
		case ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113: // TEST-NET-3
			return false
		case ip4[0] >= 224:
			return false
		}
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	// IPv6 documentation prefix 2001:db8::/32
	if len(ip) == net.IPv6len && ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return true
}
