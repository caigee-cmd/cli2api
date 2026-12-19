package runtime

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestCatalogRefreshTargetDropsHeavyFields(t *testing.T) {
	src := Item{
		ID: "a1", Provider: "qoder", Region: "cn", URL: "http://127.0.0.1:9",
		Runtime:        string(providers.RuntimeChildProcess),
		Models:         []string{"glm-5.2"},
		Catalog:        []providers.ModelInfo{{PublicModel: "glm-5.2"}},
		ModelDownUntil: map[string]time.Time{"glm-5.2": time.Now().Add(time.Hour)},
		Quota:          &accounts.QuotaSnapshot{Exceeded: true},
	}
	got := catalogRefreshTarget(src)
	if got.ID != "a1" || got.Provider != "qoder" || got.Region != "cn" || got.URL != src.URL || got.Runtime != src.Runtime {
		t.Fatalf("identity lost: %+v", got)
	}
	if got.Models != nil || got.Catalog != nil || got.ModelDownUntil != nil || got.Quota != nil {
		t.Fatalf("heavy fields must be dropped: %+v", got)
	}
}

func TestQuotaSweepTargetKeepsCoolingScalars(t *testing.T) {
	until := time.Now().Add(time.Hour)
	src := Item{
		ID: "a1", Provider: "devin", URL: "http://127.0.0.1:9",
		RuntimeState: "ready",
		DownUntil:    until, UpstreamDownUntil: until,
		LastKind: accounts.KindQuota, UpstreamKind: accounts.KindQuota,
		Models:         []string{"keep-out"},
		ModelDownUntil: map[string]time.Time{"m": until},
	}
	got := quotaSweepTarget(src)
	if got.ID != "a1" || got.Provider != "devin" || got.URL != src.URL || got.RuntimeState != "ready" {
		t.Fatalf("identity lost: %+v", got)
	}
	if !got.UpstreamDownUntil.Equal(until) {
		t.Fatalf("UpstreamDownUntil lost: %v", got.UpstreamDownUntil)
	}
	if got.UpstreamKind != accounts.KindQuota || got.LastKind != accounts.KindQuota {
		t.Fatalf("kind fields lost: %+v", got)
	}
	if got.Models != nil || got.ModelDownUntil != nil {
		t.Fatalf("maps/slices must be dropped: %+v", got)
	}
	if !got.AccountUpstreamQuotaCooling(time.Now()) {
		t.Fatal("quota cooling scalars must still classify as cooling")
	}
}
