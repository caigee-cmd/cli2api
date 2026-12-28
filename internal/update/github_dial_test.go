package update

import (
	"context"
	"net/http"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestGitHubReleaseSourceRejectsRedirectsAndPinsDial(t *testing.T) {
	prev := providers.CloudDialGuardExempt.Load()
	providers.CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { providers.CloudDialGuardExempt.Store(prev) })

	source := NewGitHubReleaseSource("caigee-cmd/cli2api", "secret-token")
	if source.client == nil || source.client.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect")
	}
	if err := source.client.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect=%v want ErrUseLastResponse", err)
	}
	switch rt := source.client.Transport.(type) {
	case *http.Transport:
		if _, err := rt.DialContext(context.Background(), "tcp", "169.254.169.254:443"); err == nil {
			t.Fatal("expected dial guard to block link-local metadata")
		}
	default:
		req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := source.client.Transport.RoundTrip(req); err == nil {
			t.Fatal("expected pinning RoundTripper to block link-local metadata")
		}
	}
}
