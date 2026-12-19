package providers

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestNewHTTPClientSharesTransport(t *testing.T) {
	a := NewHTTPClient(0)
	b := NewHTTPClient(30 * time.Second)
	if a.Transport == nil || b.Transport == nil {
		t.Fatal("expected shared transport")
	}
	if a.Transport != b.Transport {
		t.Fatal("clients must reuse one keep-alive pool")
	}
	if a.Timeout != 0 || b.Timeout != 30*time.Second {
		t.Fatalf("timeouts a=%s b=%s", a.Timeout, b.Timeout)
	}
	def := DefaultHTTPClient()
	if def == nil || def.Transport != a.Transport || def.Timeout != 0 {
		t.Fatalf("DefaultHTTPClient must share the keep-alive pool: %#v", def)
	}
	if DefaultHTTPClient() != def {
		t.Fatal("DefaultHTTPClient must be process-wide")
	}
}

func TestNewVersionFeedHTTPClientRejectsRedirectsAndPinsDial(t *testing.T) {
	prev := CloudDialGuardExempt.Load()
	CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { CloudDialGuardExempt.Store(prev) })

	client := NewVersionFeedHTTPClient()
	if client == nil || client.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect")
	}
	if client.Timeout != 8*time.Second {
		t.Fatalf("timeout=%s want 8s", client.Timeout)
	}
	if err := client.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect=%v want ErrUseLastResponse", err)
	}
	switch rt := client.Transport.(type) {
	case *http.Transport:
		if _, err := rt.DialContext(context.Background(), "tcp", "169.254.169.254:443"); err == nil {
			t.Fatal("expected dial guard to block link-local metadata")
		}
	default:
		req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Transport.RoundTrip(req); err == nil {
			t.Fatal("expected pinning RoundTripper to block link-local metadata")
		}
	}
}
