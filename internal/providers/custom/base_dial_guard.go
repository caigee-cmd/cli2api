package custom

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

const customBaseDNSLookupLimit = 5 * time.Second

// withCustomBaseDialGuard rejects dials to link-local / multicast /
// unspecified addresses so a hostname that DNS-rebounds to cloud metadata
// cannot receive Authorization headers. RFC1918 and loopback stay allowed
// (admin LAN gateways such as Ollama).
//
// Direct and SOCKS paths wrap DialContext so the concrete dialed IP is
// checked. HTTP(S) forward proxies dial the proxy instead of the upstream,
// so each RoundTrip IP-pins the request URL (CONNECT cannot rebind) while
// keeping Host / TLS SNI on the original hostname.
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
			if err := checkCustomBaseDialAddress(address); err != nil {
				return nil, err
			}
			return prevDial(ctx, network, address)
		}
	} else {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			return checkCustomBaseDialAddress(address)
		}
		cloned.DialContext = dialer.DialContext
	}
	if usesHTTPForwardProxy(cloned.Proxy) {
		client.Transport = &customBasePinningRT{base: cloned}
	} else {
		client.Transport = cloned
	}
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

type customBasePinningRT struct {
	base *http.Transport
}

func (p *customBasePinningRT) RoundTrip(req *http.Request) (*http.Response, error) {
	if p == nil || p.base == nil {
		return nil, fmt.Errorf("custom base transport is nil")
	}
	if err := pinCustomBaseRequest(req.Context(), req, p.base); err != nil {
		return nil, err
	}
	return p.base.RoundTrip(req)
}

// pinCustomBaseRequest rewrites req.URL to a concrete allowed IP so an HTTP
// proxy CONNECT cannot follow a later DNS rebinding to link-local metadata.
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
	addrs, err := net.DefaultResolver.LookupIPAddr(lookupCtx, host)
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
