package codearts

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestIsPublicImageIP(t *testing.T) {
	public := []string{"8.8.8.8", "1.1.1.1", "172.32.0.1", "100.128.0.1", "2606:4700:4700::1111"}
	for _, raw := range public {
		if !isPublicImageIP(net.ParseIP(raw)) {
			t.Errorf("%s should be treated as public", raw)
		}
	}
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1", "255.255.255.255",
		"198.18.0.1", "192.0.2.1", "203.0.113.1", "240.0.0.1",
		"::1", "fe80::1", "fc00::1", "fd12::1", "::ffff:127.0.0.1", "2001:db8::1",
	}
	for _, raw := range blocked {
		if isPublicImageIP(net.ParseIP(raw)) {
			t.Errorf("%s should be blocked", raw)
		}
	}
	if isPublicImageIP(nil) {
		t.Error("nil IP must not be public")
	}
}

func TestValidateImageFetchURL(t *testing.T) {
	for _, raw := range []string{"https://example.com/a.png", "http://example.com:8080/a.png?x=1"} {
		if _, err := validateImageFetchURL(raw); err != nil {
			t.Errorf("validate(%q) error: %v", raw, err)
		}
	}
	for _, raw := range []string{
		"", "not-a-url", "/relative.png", "file:///etc/passwd", "ftp://example.com/a.png",
		"https://user:pass@example.com/a.png", "data:image/png;base64,AAAA", "http:///a.png",
	} {
		if _, err := validateImageFetchURL(raw); err == nil {
			t.Errorf("validate(%q) should fail", raw)
		}
	}
}

func TestCheckImageDialAddressBlocksNonPublicIPs(t *testing.T) {
	if err := checkImageDialAddress("127.0.0.1:80"); err == nil {
		t.Fatal("loopback dial address must be rejected")
	}
	if err := checkImageDialAddress("[::1]:443"); err == nil {
		t.Fatal("IPv6 loopback dial address must be rejected")
	}
	if err := checkImageDialAddress("169.254.169.254:80"); err == nil {
		t.Fatal("metadata dial address must be rejected")
	}
	if err := checkImageDialAddress("93.184.216.34:443"); err != nil {
		t.Fatalf("public dial address rejected: %v", err)
	}
	if err := checkImageDialAddress("not-an-ip:443"); err == nil {
		t.Fatal("non-IP dial address must be rejected")
	}
}

func TestInlineImageURLBlocksNonPublicHostsByDefault(t *testing.T) {
	t.Setenv(imageFetchAllowPrivateEnv, "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(testPNG())
	}))
	defer server.Close()
	client := NewClient(&memoryStore{payload: mustTestCredential(t)})
	cases := []string{
		server.URL + "/a.png",
		"http://169.254.169.254/latest/meta-data/iam/security-credentials/",
		"http://10.255.255.1/a.png",
		strings.Replace(server.URL, "127.0.0.1", "localhost", 1) + "/a.png",
	}
	for _, raw := range cases {
		if _, err := inlineImageURL(context.Background(), client.http, client.images, raw); err == nil {
			t.Errorf("inline(%q) should be blocked", raw)
			continue
		} else if !strings.Contains(err.Error(), "public") && !strings.Contains(err.Error(), "non-public") && !strings.Contains(err.Error(), "resolved") {
			t.Errorf("inline(%q) error = %v, want a public-address rejection", raw, err)
		}
	}
}

func TestInlineImageURLRejectsNonImagePayload(t *testing.T) {
	t.Setenv(imageFetchAllowPrivateEnv, "1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body>login</body></html>"))
	}))
	defer server.Close()
	client := NewClient(&memoryStore{payload: mustTestCredential(t)})
	_, err := inlineImageURL(context.Background(), client.http, client.images, server.URL+"/fake.png")
	if err == nil || !strings.Contains(err.Error(), "not an image") {
		t.Fatalf("error = %v, want non-image rejection", err)
	}
}

func TestInlineImageURLRejectsBadRedirects(t *testing.T) {
	t.Setenv(imageFetchAllowPrivateEnv, "1")
	// The production CodeArts client refuses redirects outright; use a plain
	// client so the guard's own per-hop CheckRedirect logic is exercised.
	following := func(client *Client) *http.Client {
		return &http.Client{Transport: client.http.Transport}
	}
	t.Run("too many redirects", func(t *testing.T) {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, server.URL+"/next", http.StatusFound)
		}))
		defer server.Close()
		client := NewClient(&memoryStore{payload: mustTestCredential(t)})
		_, err := inlineImageURL(context.Background(), following(client), client.images, server.URL+"/start")
		if err == nil || !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("error = %v, want redirect rejection", err)
		}
	})
	t.Run("file scheme hop", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "file:///etc/passwd")
			w.WriteHeader(http.StatusFound)
		}))
		defer server.Close()
		client := NewClient(&memoryStore{payload: mustTestCredential(t)})
		_, err := inlineImageURL(context.Background(), following(client), client.images, server.URL+"/start")
		if err == nil || !strings.Contains(err.Error(), "redirect") {
			t.Fatalf("error = %v, want redirect rejection", err)
		}
	})
	t.Run("production client never follows redirects", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
		}))
		defer server.Close()
		client := NewClient(&memoryStore{payload: mustTestCredential(t)})
		_, err := inlineImageURL(context.Background(), client.http, client.images, server.URL+"/start")
		if err == nil || !strings.Contains(err.Error(), "302") {
			t.Fatalf("error = %v, want the 302 surfaced as a failed download", err)
		}
	})
}

// The dial-time guard is what closes the DNS-rebinding window: even if
// pre-flight saw a public address, the connection itself is refused when the
// resolved IP is loopback/private.
func TestImageFetchClientGuardsActualDialAddress(t *testing.T) {
	noProxy := func(*http.Request) (*url.URL, error) { return nil, nil }
	base := &http.Client{Transport: &http.Transport{Proxy: noProxy}}
	req, err := http.NewRequest(http.MethodGet, "http://images.example.com/a.png", nil)
	if err != nil {
		t.Fatal(err)
	}
	guarded, cleanup := imageFetchClient(context.Background(), base, req, false)
	defer cleanup()
	if guarded == base {
		t.Fatal("expected a cloned client, not the base pointer")
	}
	tr, ok := guarded.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T", guarded.Transport)
	}
	if _, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:80"); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("dial error = %v, want non-public address rejection", err)
	}
	if tr == base.Transport {
		t.Fatal("guard must clone the base transport instead of mutating it")
	}
}

func TestImageFetchClientIgnoresAmbientHTTPProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("http_proxy", "http://127.0.0.1:9")
	t.Setenv("https_proxy", "http://127.0.0.1:9")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	base := &http.Client{Transport: &http.Transport{}}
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
		t.Fatalf("Proxy = %v, want direct dial (ignore ambient HTTP_PROXY)", proxyURL)
	}
}
