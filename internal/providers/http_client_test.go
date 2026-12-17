package providers

import (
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
