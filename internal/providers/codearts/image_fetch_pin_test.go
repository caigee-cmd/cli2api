package codearts

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestImageFetchClientPinsURLUnderExplicitProxy(t *testing.T) {
	proxyURL, err := url.Parse("http://operator-proxy.example:8080")
	if err != nil {
		t.Fatal(err)
	}
	explicit := func(*http.Request) (*url.URL, error) { return proxyURL, nil }
	base := &http.Client{Transport: &http.Transport{Proxy: explicit}}
	req, err := http.NewRequest(http.MethodGet, "https://8.8.8.8/a.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := imageFetchClient(context.Background(), base, req, false)
	defer cleanup()
	if got, _, _ := net.SplitHostPort(req.URL.Host); got != "8.8.8.8" {
		t.Fatalf("URL.Host = %q, want pinned 8.8.8.8", req.URL.Host)
	}
	if req.Host != "8.8.8.8" {
		t.Fatalf("Host = %q, want original hostname", req.Host)
	}
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.ServerName != "8.8.8.8" {
		t.Fatalf("TLS ServerName = %v, want 8.8.8.8", tr.TLSClientConfig)
	}
}

func TestImageFetchClientWrapsExistingDialContext(t *testing.T) {
	noProxy := func(*http.Request) (*url.URL, error) { return nil, nil }
	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: noProxy, DialContext: prev}}
	req, err := http.NewRequest(http.MethodGet, "http://images.example.com/a.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := imageFetchClient(context.Background(), base, req, false)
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

func TestImageFetchClientAllowsSOCKSHostnameDial(t *testing.T) {
	prevLookup := imageLookupIPAddr
	t.Cleanup(func() { imageLookupIPAddr = prevLookup })
	imageLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if host != "cdn.example.com" {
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
	req, err := http.NewRequest(http.MethodGet, "https://cdn.example.com/a.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := imageFetchClient(context.Background(), base, req, false)
	defer cleanup()
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "cdn.example.com:443"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want wrapped upstream dial", err)
	}
	if prevCalls != 1 || sawAddress != "cdn.example.com:443" {
		t.Fatalf("prev dial calls=%d address=%q, want original hostname", prevCalls, sawAddress)
	}
}

func TestImageFetchClientRejectsSOCKSHostnameToPrivate(t *testing.T) {
	prevLookup := imageLookupIPAddr
	t.Cleanup(func() { imageLookupIPAddr = prevLookup })
	imageLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}

	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	req, err := http.NewRequest(http.MethodGet, "https://evil.example/a.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := imageFetchClient(context.Background(), base, req, false)
	defer cleanup()
	tr := guarded.Transport.(*http.Transport)
	if _, err := tr.DialContext(context.Background(), "tcp", "evil.example:443"); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("dial error = %v, want non-public", err)
	}
	if prevCalls != 0 {
		t.Fatalf("prev dial called %d times on blocked hostname", prevCalls)
	}
}
