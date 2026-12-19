package custom

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/tracectx"
	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

const customBaseDNSLookupLimit = 5 * time.Second

// customLookupIPAddr resolves hostnames for dial/CONNECT checks. Tests replace it.
var customLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

// withCustomBaseDialGuard rejects dials to link-local / multicast /
// unspecified addresses so a hostname that DNS-rebounds to cloud metadata
// cannot receive Authorization headers. RFC1918 and loopback stay allowed
// (admin LAN gateways such as Ollama).
//
// Direct and SOCKS paths wrap DialContext. HTTP(S) forward proxies dial the
// proxy instead of the upstream, so each RoundTrip IP-pins the request URL
// (CONNECT cannot rebind) while keeping Host / TLS SNI on the original hostname.
func withCustomBaseDialGuard(base *http.Client) *http.Client {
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
	prevDial := cloned.DialContext
	if prevDial != nil {
		cloned.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			// SOCKS dialers receive hostnames; resolve+validate then dial the
			// original address so socks5h can keep remote DNS.
			if err := allowCustomBaseDialTarget(ctx, address); err != nil {
				return nil, err
			}
			return prevDial(ctx, network, address)
		}
	} else {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			// Control runs after the dialer resolved the host to an IP.
			return checkCustomBaseDialAddress(address)
		}
		cloned.DialContext = dialer.DialContext
	}
	if usesHTTPForwardProxy(cloned.Proxy) {
		client.Transport = &customBasePinningRT{base: cloned, hosts: map[string]*http.Transport{}}
	} else {
		client.Transport = &customBaseGuardedRT{base: cloned}
	}
	return &client
}

type customBaseGuardedRT struct {
	base *http.Transport
}

func (g *customBaseGuardedRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if g == nil || g.base == nil {
		return nil, fmt.Errorf("custom base transport is nil")
	}
	return g.base.RoundTrip(tracectx.InjectHTTP(req))
}

func (g *customBaseGuardedRT) CloseIdleConnections() {
	if g != nil && g.base != nil {
		g.base.CloseIdleConnections()
	}
}

func (g *customBaseGuardedRT) UnwrapRoundTripper() http.RoundTripper {
	if g == nil {
		return nil
	}
	return g.base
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

type customBasePinningRT struct {
	base      *http.Transport
	mu        sync.Mutex
	hosts     map[string]*http.Transport
	hostOrder []string
}

func (p *customBasePinningRT) UnwrapRoundTripper() http.RoundTripper {
	if p == nil {
		return nil
	}
	return p.base
}

func (p *customBasePinningRT) CloseIdleConnections() {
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

func (p *customBasePinningRT) transportFor(scheme, hostname string) *http.Transport {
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
	if len(p.hostOrder) >= 64 {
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

func (p *customBasePinningRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if p == nil || p.base == nil {
		return nil, fmt.Errorf("custom base transport is nil")
	}
	if req == nil || req.URL == nil {
		return nil, fmt.Errorf("custom base request is nil")
	}
	hostname := req.URL.Hostname()
	if hostname == "" {
		return nil, fmt.Errorf("custom base url host is required")
	}
	ip, err := pickCustomBaseIP(req.Context(), hostname)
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

// pinCustomBaseRequest rewrites req.URL to a concrete allowed IP so an HTTP
// proxy CONNECT cannot follow a later DNS rebinding to link-local metadata.
// Kept for unit tests that verify the pinning rule in isolation; production
// RoundTrip clones the request and uses per-host TLS configs.
func pinCustomBaseRequest(ctx context.Context, req *http.Request, tr *http.Transport) error {
	if req == nil || req.URL == nil {
		return nil
	}
	hostname := req.URL.Hostname()
	if hostname == "" {
		return fmt.Errorf("custom base url host is required")
	}
	ip, err := pickCustomBaseIP(ctx, hostname)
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

func pickCustomBaseIP(ctx context.Context, host string) (net.IP, error) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return nil, fmt.Errorf("custom base url host is required")
	}
	if ip := net.ParseIP(host); ip != nil {
		if err := checkCustomBaseIP(ip); err != nil {
			return nil, err
		}
		return ip, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, customBaseDNSLookupLimit)
	defer cancel()
	addrs, err := customLookupIPAddr(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("custom base url host %s could not be resolved", host)
	}
	var picked net.IP
	for _, addr := range addrs {
		if err := checkCustomBaseIP(addr.IP); err != nil {
			return nil, fmt.Errorf("custom base url host %s resolves to a blocked address: %w", host, err)
		}
		if picked == nil {
			picked = addr.IP
		}
	}
	return picked, nil
}

func checkCustomBaseIP(ip net.IP) error {
	if ip == nil {
		return fmt.Errorf("custom base dial address is not an IP address")
	}
	if ip.IsLoopback() {
		return nil
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("custom base dial to %s is blocked", ip.String())
	}
	return nil
}

// allowCustomBaseDialTarget validates a dial address that may be either an IP
// or a hostname. Hostnames are resolved and every answer must pass
// checkCustomBaseIP; the caller still dials the original address (SOCKS/socks5h).
func allowCustomBaseDialTarget(ctx context.Context, address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return checkCustomBaseIP(ip)
	}
	_, err = pickCustomBaseIP(ctx, host)
	return err
}

func checkCustomBaseDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return fmt.Errorf("custom base dial address %q is not an IP address", address)
	}
	return checkCustomBaseIP(ip)
}
