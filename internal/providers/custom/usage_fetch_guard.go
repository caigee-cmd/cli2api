package custom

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

// Usage-script URLs are operator-configured, but they carry API keys in
// headers. Without host/dial checks a crafted template can point HTTPS at
// cloud metadata or a LAN admin port. Loopback stays allowed (local billing
// endpoints); other non-public targets require CLI2API_USAGE_FETCH_ALLOW_PRIVATE=1.
const (
	usageFetchAllowPrivateEnv = "CLI2API_USAGE_FETCH_ALLOW_PRIVATE"
	usageMaxRedirects         = 3
	usageDialTimeout          = 15 * time.Second
	usageDNSLookupLimit       = 5 * time.Second
)

func usageFetchAllowsPrivateHosts() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(usageFetchAllowPrivateEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// isPublicUsageIP mirrors CodeArts image-fetch public-IP policy.
func isPublicUsageIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0:
			return false
		case v4[0] == 10:
			return false
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127:
			return false
		case v4[0] == 127:
			return false
		case v4[0] == 169 && v4[1] == 254:
			return false
		case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
			return false
		case v4[0] == 192 && v4[1] == 168:
			return false
		case v4[0] == 192 && v4[1] == 0 && (v4[2] == 0 || v4[2] == 2):
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19):
			return false
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100:
			return false
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113:
			return false
		case v4[0] >= 224:
			return false
		}
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if len(ip) == net.IPv6len && ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return true
}

func checkUsageHost(ctx context.Context, host string, allowPrivate bool) error {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return fmt.Errorf("custom usage request url host is required")
	}
	// Loopback always allowed: matches cleartext localhost billing templates.
	if isLoopbackHost(host) {
		return nil
	}
	if allowPrivate {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicUsageIP(ip) {
			return fmt.Errorf("custom usage request url host %s is not a public address", host)
		}
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, usageDNSLookupLimit)
	defer cancel()
	addrs, err := usageLookupIPAddr(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return fmt.Errorf("custom usage request url host %s could not be resolved", host)
	}
	for _, addr := range addrs {
		if !isPublicUsageIP(addr.IP) {
			return fmt.Errorf("custom usage request url host %s resolves to a non-public address", host)
		}
	}
	return nil
}

// usageLookupIPAddr resolves hostnames for dial/CONNECT checks. Tests replace it.
var usageLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

// allowUsageDialTarget validates a dial address that may be either an IP or a
// hostname. Hostnames are resolved and every answer must pass usage public-IP
// rules; the caller still dials the original address (SOCKS/socks5h).
func allowUsageDialTarget(ctx context.Context, address string, allowPrivate bool) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return checkUsageDialAddress(address)
	}
	_, err = pickUsageDialIP(ctx, host, allowPrivate)
	return err
}

func checkUsageDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return fmt.Errorf("custom usage dial address %q is not an IP address", address)
	}
	if ip.IsLoopback() {
		return nil
	}
	if !isPublicUsageIP(ip) {
		return fmt.Errorf("custom usage host resolves to a non-public address %s", ip.String())
	}
	return nil
}

// pickUsageDialIP chooses one address that checkUsageHost would accept.
func pickUsageDialIP(ctx context.Context, host string, allowPrivate bool) (net.IP, error) {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return nil, fmt.Errorf("custom usage request url host is required")
	}
	if isLoopbackHost(host) {
		if ip := net.ParseIP(host); ip != nil {
			return ip, nil
		}
		return net.IPv4(127, 0, 0, 1), nil
	}
	if allowPrivate {
		if ip := net.ParseIP(host); ip != nil {
			return ip, nil
		}
		lookupCtx, cancel := context.WithTimeout(ctx, usageDNSLookupLimit)
		defer cancel()
		addrs, err := usageLookupIPAddr(lookupCtx, host)
		if err != nil || len(addrs) == 0 {
			return nil, fmt.Errorf("custom usage request url host %s could not be resolved", host)
		}
		return addrs[0].IP, nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if !isPublicUsageIP(ip) {
			return nil, fmt.Errorf("custom usage request url host %s is not a public address", host)
		}
		return ip, nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, usageDNSLookupLimit)
	defer cancel()
	addrs, err := usageLookupIPAddr(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("custom usage request url host %s could not be resolved", host)
	}
	var picked net.IP
	for _, addr := range addrs {
		if !isPublicUsageIP(addr.IP) {
			return nil, fmt.Errorf("custom usage request url host %s resolves to a non-public address", host)
		}
		if picked == nil {
			picked = addr.IP
		}
	}
	return picked, nil
}

// pinUsageRequest rewrites req.URL to a concrete IP for HTTP-proxy CONNECT
// while keeping the original hostname for Host / TLS SNI.
func pinUsageRequest(ctx context.Context, req *http.Request, tr *http.Transport, allowPrivate bool) error {
	if req == nil || req.URL == nil {
		return nil
	}
	hostname := req.URL.Hostname()
	if hostname == "" {
		return fmt.Errorf("custom usage request url host is required")
	}
	ip, err := pickUsageDialIP(ctx, hostname, allowPrivate)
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

// usageGuardedClient clones the base client with redirect + dial guards.
func usageGuardedClient(ctx context.Context, base *http.Client, req *http.Request, allowPrivate bool) (*http.Client, func()) {
	cleanup := func() {}
	if base == nil {
		return http.DefaultClient, cleanup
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
		if len(via) > usageMaxRedirects {
			return fmt.Errorf("custom usage request exceeded %d redirects", usageMaxRedirects)
		}
		if err := validateUsageURL(next.URL.String()); err != nil {
			return fmt.Errorf("custom usage redirect rejected: %w", err)
		}
		if err := checkUsageHost(ctx, next.URL.Hostname(), allowPrivate); err != nil {
			return fmt.Errorf("custom usage redirect rejected: %w", err)
		}
		if cloned != nil {
			if err := pinUsageRequest(ctx, next, cloned, allowPrivate); err != nil {
				return fmt.Errorf("custom usage redirect rejected: %w", err)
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
	// Untrusted usage URLs must dial the destination so Control can refuse
	// DNS-rebinding to private/metadata IPs. Ambient HTTP(S)_PROXY would
	// dial the proxy instead and skip that check; only an explicit
	// Transport.Proxy (operator account/global proxy) may keep the proxy path.
	if cloned.Proxy == nil {
		cloned.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	proxyURL, err := cloned.Proxy(req)
	useHTTPProxy := err != nil || proxyURL != nil
	if useHTTPProxy {
		if err := pinUsageRequest(ctx, req, cloned, allowPrivate); err != nil {
			client.Transport = usageRoundTripError(err)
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
				if err := allowUsageDialTarget(ctx, address, allowPrivate); err != nil {
					return nil, err
				}
				return prevDial(ctx, network, address)
			}
		} else {
			dialer := &net.Dialer{Timeout: usageDialTimeout, KeepAlive: 30 * time.Second}
			dialer.Control = func(_, address string, _ syscall.RawConn) error {
				// Control runs after the dialer resolved the host to an IP.
				return checkUsageDialAddress(address)
			}
			cloned.DialContext = dialer.DialContext
		}
	}
	client.Transport = cloned
	return &client, cleanup
}

func usageRoundTripError(err error) http.RoundTripper {
	return usageRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, err })
}

type usageRoundTripFunc func(*http.Request) (*http.Response, error)

func (f usageRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
