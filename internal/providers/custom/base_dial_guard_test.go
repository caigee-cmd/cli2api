package custom

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestCustomBaseDialGuardPinsUnderHTTPProxy(t *testing.T) {
	proxyURL, err := url.Parse("http://operator-proxy.example:8080")
	if err != nil {
		t.Fatal(err)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	guarded := withCustomBaseDialGuard(base)
	rt, ok := guarded.Transport.(*customBasePinningRT)
	if !ok {
		t.Fatalf("transport type = %T, want pinning RoundTripper under HTTP proxy", guarded.Transport)
	}
	req, err := http.NewRequest(http.MethodPost, "https://8.8.8.8/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pinCustomBaseRequest(context.Background(), req, rt.base); err != nil {
		t.Fatal(err)
	}
	if got, _, splitErr := net.SplitHostPort(req.URL.Host); splitErr != nil || got != "8.8.8.8" {
		t.Fatalf("URL.Host = %q, want pinned 8.8.8.8", req.URL.Host)
	}
	if req.Host != "8.8.8.8" {
		t.Fatalf("Host = %q, want original hostname", req.Host)
	}
	if rt.base.TLSClientConfig == nil || rt.base.TLSClientConfig.ServerName != "8.8.8.8" {
		t.Fatalf("TLS ServerName = %v, want 8.8.8.8", rt.base.TLSClientConfig)
	}
}

func TestCustomBaseDialGuardRejectsLinkLocalPin(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if err != nil {
		t.Fatal(err)
	}
	err = pinCustomBaseRequest(context.Background(), req, &http.Transport{})
	if err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("error = %v, want blocked link-local", err)
	}
}

func TestCustomBaseDialGuardWrapsExistingDialContext(t *testing.T) {
	noProxy := func(*http.Request) (*url.URL, error) { return nil, nil }
	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: noProxy, DialContext: prev}}
	guarded := withCustomBaseDialGuard(base)
	wrapped, ok := guarded.Transport.(*customBaseGuardedRT)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	tr := wrapped.base
	if _, err := tr.DialContext(context.Background(), "tcp", "169.254.169.254:80"); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("dial error = %v, want blocked", err)
	}
	if prevCalls != 0 {
		t.Fatalf("prev dial called %d times on blocked address", prevCalls)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "192.168.1.10:11434"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want wrapped upstream dial for LAN", err)
	}
	if prevCalls != 1 {
		t.Fatalf("prev dial calls = %d, want 1", prevCalls)
	}
}

type proxyFakeStore struct {
	fakeStore
	proxyURL string
}

func (s *proxyFakeStore) Get(_ context.Context, id string) (accounts.Account, error) {
	return accounts.Account{ID: id, Provider: ProviderID, ProviderRegion: RegionAPI, ProxyURL: s.proxyURL}, nil
}

func TestHTTPClientAppliesDialGuardWithProxy(t *testing.T) {
	store := &proxyFakeStore{proxyURL: "http://127.0.0.1:9"}
	client := NewClient(store)
	got, err := client.httpClient(context.Background(), "a1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Transport.(*customBasePinningRT); !ok {
		t.Fatalf("transport type = %T, want pinning RoundTripper when proxy is set", got.Transport)
	}
}

func TestCustomBaseDialGuardAllowsSOCKSHostnameDial(t *testing.T) {
	prevLookup := customLookupIPAddr
	t.Cleanup(func() { customLookupIPAddr = prevLookup })
	customLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if host != "api.example.com" {
			t.Fatalf("unexpected host %q", host)
		}
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}

	prevCalls := 0
	var sawAddress string
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		sawAddress = address
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	guarded := withCustomBaseDialGuard(base)
	tr, ok := guarded.Transport.(*customBaseGuardedRT)
	if !ok {
		t.Fatalf("transport type = %T, want guarded transport for SOCKS path", guarded.Transport)
	}
	if _, err := tr.base.DialContext(context.Background(), "tcp", "api.example.com:443"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want wrapped upstream dial", err)
	}
	if prevCalls != 1 || sawAddress != "api.example.com:443" {
		t.Fatalf("prev dial calls=%d address=%q, want original hostname", prevCalls, sawAddress)
	}
}

func TestCustomBaseDialGuardAllowsSOCKSHostnameToLAN(t *testing.T) {
	prevLookup := customLookupIPAddr
	t.Cleanup(func() { customLookupIPAddr = prevLookup })
	customLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("192.168.1.10")}}, nil
	}

	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	guarded := withCustomBaseDialGuard(base)
	tr := guarded.Transport.(*customBaseGuardedRT).base
	if _, err := tr.DialContext(context.Background(), "tcp", "ollama.lan:11434"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want LAN hostname allowed", err)
	}
	if prevCalls != 1 {
		t.Fatalf("prev dial calls=%d, want 1", prevCalls)
	}
}

func TestCustomBaseDialGuardRejectsHostnameResolvingToLinkLocal(t *testing.T) {
	prevLookup := customLookupIPAddr
	t.Cleanup(func() { customLookupIPAddr = prevLookup })
	customLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}

	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	guarded := withCustomBaseDialGuard(base)
	tr := guarded.Transport.(*customBaseGuardedRT).base
	if _, err := tr.DialContext(context.Background(), "tcp", "evil.example:443"); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("dial error = %v, want blocked", err)
	}
	if prevCalls != 0 {
		t.Fatalf("prev dial called %d times on blocked hostname", prevCalls)
	}
}
