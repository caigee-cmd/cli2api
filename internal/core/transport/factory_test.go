package transport_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

func TestClientWithBasePreservesRedirectAndTimeout(t *testing.T) {
	base := &http.Client{
		Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	got, err := transport.Default().ClientWithBase(base, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Timeout != base.Timeout {
		t.Fatalf("timeout=%v", got.Timeout)
	}
	if got.CheckRedirect == nil {
		t.Fatal("CheckRedirect dropped")
	}
}

func TestEffectiveProxy(t *testing.T) {
	if transport.EffectiveProxy("", "http://g:1") != "http://g:1" {
		t.Fatal("global")
	}
	if transport.EffectiveProxy("direct", "http://g:1") != "direct" {
		t.Fatal("account")
	}
}
