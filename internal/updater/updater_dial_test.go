package updater

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestExecutorHealthClientReachesLoopbackWithoutDialPin(t *testing.T) {
	prev := providers.CloudDialGuardExempt.Load()
	providers.CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { providers.CloudDialGuardExempt.Store(prev) })

	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"ready":true,"version":"v0.2.2"}`)
	}))
	defer health.Close()

	executor := NewExecutor(ExecutorConfig{HealthURL: health.URL, HealthTimeout: 2 * time.Second})
	if executor.client.CheckRedirect == nil {
		t.Fatal("expected no-redirect health client")
	}
	if err := executor.client.CheckRedirect(&http.Request{}, nil); err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect=%v want ErrUseLastResponse", err)
	}
	if err := executor.waitForVersion(context.Background(), "v0.2.2"); err != nil {
		t.Fatalf("loopback health check must succeed without dial pin: %v", err)
	}
}

func TestExecutorDownloadClientStillPinsDial(t *testing.T) {
	prev := providers.CloudDialGuardExempt.Load()
	providers.CloudDialGuardExempt.Store(false)
	t.Cleanup(func() { providers.CloudDialGuardExempt.Store(prev) })

	for name, client := range map[string]*http.Client{
		"download":          NewExecutor(ExecutorConfig{}).download,
		"fallback download": newDownloadHTTPClient(),
	} {
		switch rt := client.Transport.(type) {
		case *http.Transport:
			if _, err := rt.DialContext(context.Background(), "tcp", "169.254.169.254:443"); err == nil {
				t.Fatalf("%s: expected download dial guard to block link-local metadata", name)
			}
		default:
			req, err := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Transport.RoundTrip(req); err == nil {
				t.Fatalf("%s: expected download pinning RoundTripper to block link-local metadata", name)
			}
		}
	}
}
