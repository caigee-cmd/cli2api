package custom

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestUsageGuardedClientIgnoresAmbientHTTPProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("http_proxy", "http://127.0.0.1:9")
	t.Setenv("https_proxy", "http://127.0.0.1:9")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	base := &http.Client{Transport: &http.Transport{}}
	req, err := http.NewRequest(http.MethodGet, "https://1.1.1.1/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := usageGuardedClient(context.Background(), base, req, false)
	defer cleanup()
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	if tr.DialContext == nil {
		t.Fatal("expected dial Control when ambient HTTP_PROXY is set")
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "169.254.169.254:80"); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("dial error = %v, want non-public address rejection", err)
	}
	proxyURL, err := tr.Proxy(req)
	if err != nil {
		t.Fatalf("Proxy: %v", err)
	}
	if proxyURL != nil {
		t.Fatalf("Proxy = %v, want direct dial (no ambient HTTP_PROXY)", proxyURL)
	}
}

func TestUsageGuardedClientKeepsExplicitProxy(t *testing.T) {
	proxyURL, err := url.Parse("http://operator-proxy.example:8080")
	if err != nil {
		t.Fatal(err)
	}
	explicit := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	base := &http.Client{Transport: &http.Transport{Proxy: explicit}}
	req, err := http.NewRequest(http.MethodGet, "https://1.1.1.1/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := usageGuardedClient(context.Background(), base, req, false)
	defer cleanup()
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	got, err := tr.Proxy(req)
	if err != nil {
		t.Fatalf("Proxy: %v", err)
	}
	if got == nil || got.String() != proxyURL.String() {
		t.Fatalf("Proxy = %v, want explicit operator proxy", got)
	}
	if tr.DialContext != nil {
		t.Fatal("explicit proxy path should not install destination dial Control")
	}
}

func TestUsageGuardedClientPinsURLUnderExplicitProxy(t *testing.T) {
	proxyURL, err := url.Parse("http://operator-proxy.example:8080")
	if err != nil {
		t.Fatal(err)
	}
	explicit := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	base := &http.Client{Transport: &http.Transport{Proxy: explicit}}
	req, err := http.NewRequest(http.MethodGet, "https://1.1.1.1/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := usageGuardedClient(context.Background(), base, req, false)
	defer cleanup()
	if got, _, splitErr := net.SplitHostPort(req.URL.Host); splitErr != nil || got != "1.1.1.1" {
		t.Fatalf("URL.Host = %q, want pinned 1.1.1.1", req.URL.Host)
	}
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.ServerName != "1.1.1.1" {
		t.Fatalf("TLS ServerName = %v, want 1.1.1.1", tr.TLSClientConfig)
	}
}

func TestUsageGuardedClientWrapsExistingDialContext(t *testing.T) {
	noProxy := func(*http.Request) (*url.URL, error) { return nil, nil }
	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: noProxy, DialContext: prev}}
	req, err := http.NewRequest(http.MethodGet, "https://1.1.1.1/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := usageGuardedClient(context.Background(), base, req, false)
	defer cleanup()
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "169.254.169.254:80"); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("dial error = %v, want non-public", err)
	}
	if prevCalls != 0 {
		t.Fatalf("prev dial called %d times on blocked address", prevCalls)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "1.1.1.1:80"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want wrapped upstream dial", err)
	}
	if prevCalls != 1 {
		t.Fatalf("prev dial calls = %d, want 1", prevCalls)
	}
}

func TestUsageGuardedClientAllowsSOCKSHostnameDial(t *testing.T) {
	prevLookup := usageLookupIPAddr
	t.Cleanup(func() { usageLookupIPAddr = prevLookup })
	usageLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if host != "billing.example.com" {
			t.Fatalf("unexpected host %q", host)
		}
		return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
	}

	prevCalls := 0
	var sawAddress string
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		sawAddress = address
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	req, err := http.NewRequest(http.MethodGet, "https://billing.example.com/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := usageGuardedClient(context.Background(), base, req, false)
	defer cleanup()
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "billing.example.com:443"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want wrapped upstream dial", err)
	}
	if prevCalls != 1 || sawAddress != "billing.example.com:443" {
		t.Fatalf("prev dial calls=%d address=%q, want original hostname", prevCalls, sawAddress)
	}
}

func TestUsageGuardedClientRejectsSOCKSHostnameToPrivate(t *testing.T) {
	prevLookup := usageLookupIPAddr
	t.Cleanup(func() { usageLookupIPAddr = prevLookup })
	usageLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}

	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	req, err := http.NewRequest(http.MethodGet, "https://evil.example/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := usageGuardedClient(context.Background(), base, req, false)
	defer cleanup()
	tr := guarded.Transport.(*http.Transport)
	if _, err := tr.DialContext(context.Background(), "tcp", "evil.example:443"); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("dial error = %v, want non-public", err)
	}
	if prevCalls != 0 {
		t.Fatalf("prev dial called %d times on blocked hostname", prevCalls)
	}
}
