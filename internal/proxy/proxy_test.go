package proxy

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestParseProxyModes(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		mode Mode
	}{
		{name: "inherit", raw: "", mode: ModeInherit},
		{name: "direct", raw: "direct", mode: ModeDirect},
		{name: "http", raw: "http://proxy.example:8080", mode: ModeProxy},
		{name: "socks", raw: "socks5://proxy.example:1080", mode: ModeProxy},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			setting, err := Parse(test.raw)
			if err != nil || setting.Mode != test.mode {
				t.Fatalf("Parse(%q) = mode=%d err=%v, want mode=%d", test.raw, setting.Mode, err, test.mode)
			}
		})
	}
}

func TestParseRejectsUnsupportedProxy(t *testing.T) {
	for _, raw := range []string{"proxy.example:8080", "ftp://proxy.example:21", "http://"} {
		if _, err := Parse(raw); err == nil {
			t.Fatalf("Parse(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestEffectiveAndPreserve(t *testing.T) {
	if got := Effective("", "http://global:8080"); got != "http://global:8080" {
		t.Fatalf("effective inherited proxy = %q", got)
	}
	if got := Effective("direct", "http://global:8080"); got != "direct" {
		t.Fatalf("effective account proxy = %q", got)
	}
	existing := "http://user:secret@proxy.example:8080"
	masked := Redact(existing)
	if masked != "http://user:%2A%2A%2A%2A%2A%2A@proxy.example:8080" {
		t.Fatalf("redacted proxy = %q", masked)
	}
	if got := Preserve(existing, masked); got != existing {
		t.Fatalf("preserved proxy = %q", got)
	}
	if got := Preserve(existing, "direct"); got != "direct" {
		t.Fatalf("replacement proxy = %q", got)
	}
}

func TestNewTransport(t *testing.T) {
	transport, err := NewTransport("direct")
	if err != nil || transport == nil || transport.Proxy != nil {
		t.Fatalf("direct transport = %#v err=%v", transport, err)
	}
	transport, err = NewTransport("http://proxy.example:8080")
	if err != nil || transport == nil {
		t.Fatalf("proxy transport = %#v err=%v", transport, err)
	}
	req, _ := http.NewRequest(http.MethodGet, "https://example.com", nil)
	proxyURL, err := transport.Proxy(req)
	if err != nil || proxyURL.String() != "http://proxy.example:8080" {
		t.Fatalf("transport proxy = %v err=%v", proxyURL, err)
	}
}

func TestValidateHTTPOnly(t *testing.T) {
	for _, raw := range []string{
		"",
		"direct",
		"none",
		"http://proxy.example:8080",
		"https://proxy.example:8443",
	} {
		if err := ValidateHTTPOnly(raw); err != nil {
			t.Fatalf("ValidateHTTPOnly(%q): %v", raw, err)
		}
	}

	for _, raw := range []string{
		"socks5://proxy.example:1080",
		"socks5h://proxy.example:1080",
	} {
		if err := ValidateHTTPOnly(raw); err == nil {
			t.Fatalf("ValidateHTTPOnly(%q) unexpectedly succeeded", raw)
		}
	}

	// Syntax errors still surface.
	if err := ValidateHTTPOnly("ftp://proxy.example:21"); err == nil {
		t.Fatal("ValidateHTTPOnly accepted an unsupported scheme it should reject at parse time")
	}
}

func TestSOCKSDialHonorsContextCancellation(t *testing.T) {
	// A listener that accepts TCP but never completes the SOCKS5 handshake.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			// Hold the connection open without replying.
			_ = conn
		}
	}()

	transport, err := NewTransport("socks5://" + listener.Addr().String())
	if err != nil {
		t.Fatalf("NewTransport: %v", err)
	}
	if transport == nil || transport.DialContext == nil {
		t.Fatal("SOCKS transport has no DialContext")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err = transport.DialContext(ctx, "tcp", "example.com:443")
	if err == nil {
		t.Fatal("dial through a stalled SOCKS proxy unexpectedly succeeded")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("dial did not abort on context cancellation: took %v", elapsed)
	}

	// An already-cancelled context fails fast without dialing.
	cancelled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := transport.DialContext(cancelled, "tcp", "example.com:443"); err == nil {
		t.Fatal("dial with a cancelled context unexpectedly succeeded")
	}
}
