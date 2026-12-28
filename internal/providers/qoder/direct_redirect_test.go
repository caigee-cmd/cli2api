package qoder

import (
	"context"
	"net/http"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestDirectHTTPClientRejectsRedirects(t *testing.T) {
	direct := NewDirect(nil, nil)
	if direct.http == nil || direct.http.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect on Direct base client")
	}
	if err := direct.http.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect=%v want ErrUseLastResponse", err)
	}

	prev := providers.CloudDialGuardExempt.Load()
	providers.CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { providers.CloudDialGuardExempt.Store(prev) })

	got, err := direct.httpClient(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	switch rt := got.Transport.(type) {
	case *http.Transport:
		if _, err := rt.DialContext(context.Background(), "tcp", "169.254.169.254:443"); err == nil {
			t.Fatal("expected dial guard to block link-local metadata")
		}
	default:
		req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := got.Transport.RoundTrip(req); err == nil {
			t.Fatal("expected pinning RoundTripper to block link-local metadata")
		}
	}
}
