package providers

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/tracectx"
)

func TestCloudDialGuardPinsUnderHTTPProxy(t *testing.T) {
	prev := CloudDialGuardExempt.Load()
	CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { CloudDialGuardExempt.Store(prev) })

	proxyURL, err := url.Parse("http://operator-proxy.example:8080")
	if err != nil {
		t.Fatal(err)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	guarded := WithCloudDialGuard(base)
	rt, ok := guarded.Transport.(*cloudPinningRT)
	if !ok {
		t.Fatalf("transport type = %T, want pinning RoundTripper under HTTP proxy", guarded.Transport)
	}
	req, err := http.NewRequest(http.MethodPost, "https://8.8.8.8/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pinCloudRequest(context.Background(), req, rt.base); err != nil {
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

func TestCloudDialGuardRejectsLinkLocalPin(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if err != nil {
		t.Fatal(err)
	}
	err = pinCloudRequest(context.Background(), req, &http.Transport{})
	if err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("error = %v, want blocked link-local", err)
	}
}

func TestCloudDialGuardRejectsLoopbackAndPrivateDial(t *testing.T) {
	noProxy := func(*http.Request) (*url.URL, error) { return nil, nil }
	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: noProxy, DialContext: prev}}
	guarded := WithCloudDialGuard(base)
	tr, ok := UnwrapTransport(guarded.Transport).(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	for _, addr := range []string{"169.254.169.254:443", "127.0.0.1:443", "10.0.0.1:443", "100.64.0.1:443"} {
		if _, err := tr.DialContext(context.Background(), "tcp", addr); err == nil || !strings.Contains(err.Error(), "blocked") {
			t.Fatalf("dial %s error = %v, want blocked", addr, err)
		}
	}
	if prevCalls != 0 {
		t.Fatalf("prev dial called %d times on blocked addresses", prevCalls)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "8.8.8.8:443"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want wrapped upstream dial for public IP", err)
	}
	if prevCalls != 1 {
		t.Fatalf("prev dial calls = %d, want 1", prevCalls)
	}
}

func TestApplyCloudDialGuardRespectsExempt(t *testing.T) {
	prev := CloudDialGuardExempt.Load()
	t.Cleanup(func() { CloudDialGuardExempt.Store(prev) })

	base := &http.Client{Transport: &http.Transport{}}
	CloudDialGuardExempt.Store(true)
	if got := ApplyCloudDialGuard(base); got != base {
		t.Fatal("exempt ApplyCloudDialGuard must return the same client")
	}
	CloudDialGuardExempt.Store(false)
	if got := ApplyCloudDialGuard(base); got == base {
		t.Fatal("non-exempt ApplyCloudDialGuard must wrap the client")
	}
}

func TestCloudDialGuardAllowsSOCKSHostnameDial(t *testing.T) {
	prevLookup := cloudLookupIPAddr
	t.Cleanup(func() { cloudLookupIPAddr = prevLookup })
	cloudLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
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
	// SOCKS-shaped transport: Proxy nil + custom DialContext (hostnames).
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	guarded := WithCloudDialGuard(base)
	tr, ok := UnwrapTransport(guarded.Transport).(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport for SOCKS path", guarded.Transport)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "api.example.com:443"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("dial error = %v, want wrapped upstream dial", err)
	}
	if prevCalls != 1 || sawAddress != "api.example.com:443" {
		t.Fatalf("prev dial calls=%d address=%q, want original hostname", prevCalls, sawAddress)
	}
}

func TestCloudDialGuardRejectsHostnameResolvingToLinkLocal(t *testing.T) {
	prevLookup := cloudLookupIPAddr
	t.Cleanup(func() { cloudLookupIPAddr = prevLookup })
	cloudLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("169.254.169.254")}}, nil
	}

	prevCalls := 0
	prev := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: nil, DialContext: prev}}
	guarded := WithCloudDialGuard(base)
	tr := UnwrapTransport(guarded.Transport).(*http.Transport)
	if _, err := tr.DialContext(context.Background(), "tcp", "evil.example:443"); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("dial error = %v, want blocked", err)
	}
	if prevCalls != 0 {
		t.Fatalf("prev dial called %d times on blocked hostname", prevCalls)
	}
}

func TestCloudDialGuardAllowsLoopbackHTTPProxyDial(t *testing.T) {
	prev := CloudDialGuardExempt.Load()
	CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { CloudDialGuardExempt.Store(prev) })

	proxyURL, err := url.Parse("http://127.0.0.1:7890")
	if err != nil {
		t.Fatal(err)
	}
	prevCalls := 0
	prevDial := func(ctx context.Context, network, address string) (net.Conn, error) {
		prevCalls++
		return nil, fmt.Errorf("upstream dial: %s", address)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), DialContext: prevDial}}
	guarded := WithCloudDialGuard(base)
	rt, ok := guarded.Transport.(*cloudPinningRT)
	if !ok {
		t.Fatalf("transport type = %T, want pinning RoundTripper under HTTP proxy", guarded.Transport)
	}
	if _, err := rt.base.DialContext(context.Background(), "tcp", "127.0.0.1:7890"); err == nil || !strings.Contains(err.Error(), "upstream dial") {
		t.Fatalf("proxy dial error = %v, want inner dialer reached (loopback proxy allowed)", err)
	}
	if prevCalls != 1 {
		t.Fatalf("prev dial calls = %d, want 1", prevCalls)
	}
	// Destination pin still blocks metadata.
	req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pinCloudRequest(context.Background(), req, rt.base); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("pin error = %v, want blocked metadata", err)
	}
}

func TestCloudDialGuardReusesTransportAndInjectsTrace(t *testing.T) {
	prevExempt := CloudDialGuardExempt.Load()
	CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { CloudDialGuardExempt.Store(prevExempt) })
	prevLookup := cloudLookupIPAddr
	t.Cleanup(func() { cloudLookupIPAddr = prevLookup })
	cloudLookupIPAddr = func(ctx context.Context, host string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}

	var gotHost, gotTrace string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotTrace = r.Header.Get("traceparent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	base := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}
	first := ApplyCloudDialGuard(base)
	second := ApplyCloudDialGuard(base)
	if first.Transport == nil || first.Transport != second.Transport {
		t.Fatal("cloud guarded transport was cloned per call instead of reused")
	}
	ctx, trace := tracectx.WithRequest(context.Background(), "")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://api.example.com/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := first.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if req.URL.Host != "api.example.com" {
		t.Fatalf("caller request URL was mutated: %q", req.URL.Host)
	}
	if gotHost != "api.example.com" {
		t.Fatalf("proxy Host = %q, want api.example.com", gotHost)
	}
	if !strings.HasPrefix(gotTrace, "00-"+trace.TraceID+"-") {
		t.Fatalf("outbound traceparent = %q, want trace %s", gotTrace, trace.TraceID)
	}
}
