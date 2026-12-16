package control

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestCatalogProjectsFromSnapshotAndMemoizesByGeneration(t *testing.T) {
	var gen atomic.Uint64
	gen.Store(1)
	pool := []AccountModelAllow{{
		AccountID: "acc",
		Provider:  "workbuddy",
		Region:    "cn",
		Catalog:   []providers.ModelInfo{{PublicModel: "glm-5.3", NativeModel: "glm-5.3"}},
	}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		nil,
		func() uint64 { return gen.Load() },
	)
	first, err := catalog.Get(false, "acc", CatalogModeMerge)
	if err != nil || len(first) != 1 {
		t.Fatalf("first=%v err=%v", first, err)
	}
	if catalog.CachedCount("acc", CatalogModeMerge) != 1 {
		t.Fatalf("cached count=%d", catalog.CachedCount("acc", CatalogModeMerge))
	}
	regional, err := catalog.Get(false, "acc", CatalogModeExpand)
	if err != nil || len(regional) != 1 {
		t.Fatalf("regional=%v err=%v", regional, err)
	}
	if region, _ := regional[0]["region"].(string); region != "cn" {
		t.Fatalf("region=%v", regional[0]["region"])
	}
	gen.Add(1)
	if catalog.CachedCount("acc", CatalogModeMerge) != 0 {
		t.Fatal("memo should miss after generation bump")
	}
}

func TestCatalogUnknownAccountErrors(t *testing.T) {
	catalog := NewCatalog(
		func() []AccountModelAllow {
			return []AccountModelAllow{{AccountID: "real", Provider: "qoder", Region: "global", Models: []string{"a"}}}
		},
		nil,
		func() uint64 { return 1 },
	)
	_, err := catalog.Get(false, "missing", CatalogModeMerge)
	if err == nil || err.Error() != "account missing not found" {
		t.Fatalf("err=%v", err)
	}
}

func TestCatalogRefreshCallsL0(t *testing.T) {
	var refreshed []string
	pool := []AccountModelAllow{{AccountID: "a", Provider: "qoder", Region: "cn", Models: []string{"m1"}}}
	catalog := NewCatalog(
		func() []AccountModelAllow { return pool },
		func(_ context.Context, ids []string) error {
			refreshed = append(refreshed, ids...)
			return nil
		},
		func() uint64 { return 1 },
	)
	if _, err := catalog.Get(true, "a", CatalogModeMerge); err != nil {
		t.Fatal(err)
	}
	if len(refreshed) != 1 || refreshed[0] != "a" {
		t.Fatalf("refreshed=%v", refreshed)
	}
}
