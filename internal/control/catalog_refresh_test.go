package control

import (
	"errors"
	"testing"
	"time"
)

func TestCatalogHealthTracksPerProviderOutcome(t *testing.T) {
	now := time.Date(2026, 10, 26, 3, 0, 0, 0, time.UTC)
	health := NewCatalogHealth()
	health.now = func() time.Time { return now }
	health.Attempt("qoder")
	health.Success("qoder", 14, "1.2.3")
	health.Attempt("workbuddy")
	health.Failure("workbuddy", errors.New("upstream 503"))

	rows := health.Snapshot()
	if len(rows) != 2 {
		t.Fatalf("rows=%v", rows)
	}
	if rows[0].Provider != "qoder" || rows[0].Models != 14 || rows[0].Stale || rows[0].LastError != "" || rows[0].LastClientVersion != "1.2.3" {
		t.Fatalf("qoder row=%+v", rows[0])
	}
	if rows[0].LastSuccessAt != now.Format(time.RFC3339) {
		t.Fatalf("qoder success at=%q", rows[0].LastSuccessAt)
	}
	if rows[1].Provider != "workbuddy" || !rows[1].Stale || rows[1].LastError != "upstream 503" {
		t.Fatalf("workbuddy row=%+v", rows[1])
	}

	health.Success("workbuddy", 26, "2.0.0")
	rows = health.Snapshot()
	if rows[1].Stale || rows[1].LastError != "" || rows[1].Models != 26 || rows[1].LastClientVersion != "2.0.0" {
		t.Fatalf("workbuddy after success=%+v", rows[1])
	}
}

func TestCatalogStatusSurfacesHealth(t *testing.T) {
	catalog := NewCatalog(
		func() []AccountModelAllow {
			return []AccountModelAllow{{AccountID: "a", Provider: "workbuddy", Region: "cn", Models: []string{"m"}}}
		},
		nil,
		func() uint64 { return 1 },
	)
	catalog.Health = NewCatalogHealth()
	catalog.Health.Success("workbuddy", 1, "9.9.9")
	if _, err := catalog.Get(false, "", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	status := catalog.Status()
	if status.Stale || len(status.Providers) != 1 || status.Providers[0].LastClientVersion != "9.9.9" {
		t.Fatalf("status=%+v", status)
	}
}
