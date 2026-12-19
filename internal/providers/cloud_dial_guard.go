package providers

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/tracectx"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

const (
	cloudDialDNSLookupLimit = 5 * time.Second
	maxCachedCloudGuards    = 64
	maxCloudPinHosts        = 64
)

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
	// Guarded transports are cached per underlying transport so production
	// requests reuse connections instead of cloning a fresh pool on every
	// call. The guard injects W3C traceparent itself because it wraps the
	// transport after the trace decorator was unwrapped.
	client.Transport = cloudGuards.get(tr)
	return &client
}

type cloudGuardedRT struct {
	base *http.Transport
}

func (g *cloudGuardedRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if g == nil || g.base == nil {
		return nil, fmt.Errorf("cloud dial transport is nil")
	}
	return g.base.RoundTrip(tracectx.InjectHTTP(req))
}

func (g *cloudGuardedRT) CloseIdleConnections() {
	if g != nil && g.base != nil {
		g.base.CloseIdleConnections()
	}
}

func (g *cloudGuardedRT) UnwrapRoundTripper() http.RoundTripper {
	if g == nil {
		return nil
	}
	return g.base
}

type cloudGuardCache struct {
	mu      sync.Mutex
	entries map[*http.Transport]http.RoundTripper
	order   []*http.Transport
}

var cloudGuards = &cloudGuardCache{entries: map[*http.Transport]http.RoundTripper{}}

func (c *cloudGuardCache) get(base *http.Transport) http.RoundTripper {
	if base == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if rt, ok := c.entries[base]; ok {
		return rt
	}
	var rt http.RoundTripper
	if usesHTTPForwardProxy(base.Proxy) {
		rt = &cloudPinningRT{base: base, hosts: map[string]*http.Transport{}}
	} else {
		rt = &cloudGuardedRT{base: buildDirectCloudTransport(base)}
	}
	if len(c.entries) >= maxCachedCloudGuards && len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		oldRT := c.entries[oldest]
		delete(c.entries, oldest)
		if closer, ok := oldRT.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
	}
	c.entries[base] = rt
	c.order = append(c.order, base)
	return rt
}

func buildDirectCloudTransport(base *http.Transport) *http.Transport {
	cloned := base.Clone()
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
		return cloned
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	dialer.Control = func(_, address string, _ syscall.RawConn) error {
		// Control runs after the dialer resolved the host to an IP.
		return checkCloudDialAddress(address)
	}
	cloned.DialContext = dialer.DialContext
	return cloned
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
	base      *http.Transport
	mu        sync.Mutex
	hosts     map[string]*http.Transport
	hostOrder []string
}

func (p *cloudPinningRT) UnwrapRoundTripper() http.RoundTripper {
	if p == nil {
		return nil
	}
	return p.base
}

func (p *cloudPinningRT) CloseIdleConnections() {
	if p == nil {
		return
	}
	if p.base != nil {
		p.base.CloseIdleConnections()
	}
	p.mu.Lock()
	hosts := make([]*http.Transport, 0, len(p.hosts))
	for _, tr := range p.hosts {
		hosts = append(hosts, tr)
	}
	p.mu.Unlock()
	for _, tr := range hosts {
		tr.CloseIdleConnections()
	}
}

func (p *cloudPinningRT) transportFor(scheme, hostname string) *http.Transport {
	if !strings.EqualFold(scheme, "https") {
		return p.base
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if tr := p.hosts[hostname]; tr != nil {
		return tr
	}
	tr := p.base.Clone()
	cfg := tr.TLSClientConfig
	if cfg == nil {
		cfg = &tls.Config{}
	} else {
		cfg = cfg.Clone()
	}
	cfg.ServerName = hostname
	tr.TLSClientConfig = cfg
	if p.hosts == nil {
		p.hosts = map[string]*http.Transport{}
	}
	if len(p.hostOrder) >= maxCloudPinHosts {
		oldest := p.hostOrder[0]
		p.hostOrder = p.hostOrder[1:]
		if old := p.hosts[oldest]; old != nil {
			old.CloseIdleConnections()
			delete(p.hosts, oldest)
		}
	}
	p.hosts[hostname] = tr
	p.hostOrder = append(p.hostOrder, hostname)
	return tr
}

func (p *cloudPinningRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if p == nil || p.base == nil {
		return nil, fmt.Errorf("cloud dial transport is nil")
	}
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("cloud request is nil")
	}
	hostname := req.URL.Hostname()
	if hostname == "" {
		return nil, fmt.Errorf("cloud endpoint host is required")
	}
	ip, err := pickCloudDialIP(req.Context(), hostname)
	if err != nil {
		return nil, err
	}
	port := req.URL.Port()
	if port == "" {
		if strings.EqualFold(req.URL.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	// Never mutate the caller's request: concurrent retries may share it, and
	// each per-host transport carries its own TLS ServerName so SNI cannot race.
	cloned := req.Clone(req.Context())
	if cloned.Host == "" {
		if req.URL.Port() == "" {
			cloned.Host = hostname
		} else {
			cloned.Host = net.JoinHostPort(hostname, req.URL.Port())
		}
	}
	cloned.URL.Host = net.JoinHostPort(ip.String(), port)
	cloned = tracectx.InjectHTTP(cloned)
	return p.transportFor(req.URL.Scheme, hostname).RoundTrip(cloned)
}

// pinCloudRequest is retained for unit tests that verify the pinning rule in
// isolation. Production uses cloudPinningRT.RoundTrip, which clones the
// request and uses a per-host TLS config instead of mutating shared state.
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
