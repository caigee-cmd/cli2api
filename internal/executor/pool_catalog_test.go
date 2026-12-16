package executor

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestMergeCatalogDerivesRoutingIDsAndBumpsGeneration(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "workbuddy", Region: "cn"})
	before := p.CatalogGeneration()
	p.MergeCatalog("a", []providers.ModelInfo{
		{PublicModel: "glm-5.3", NativeModel: "glm-5.3", Free: true},
		{PublicModel: "flash", NativeModel: "deep-model", DisplayName: "Flash"},
	}, "2.1.0", "workbuddy-cn")
	item, ok := p.ByID("a")
	if !ok || len(item.Catalog) != 2 {
		t.Fatalf("catalog=%v ok=%v", item.Catalog, ok)
	}
	if item.CatalogClientVersion != "2.1.0" || item.CatalogVersionChannel != "workbuddy-cn" {
		t.Fatalf("identity=%q/%q", item.CatalogClientVersion, item.CatalogVersionChannel)
	}
	if item.ModelsAt.IsZero() {
		t.Fatal("ModelsAt unset")
	}
	if len(item.FreeModels) == 0 {
		t.Fatal("expected free model spellings")
	}
	if p.CatalogGeneration() <= before {
		t.Fatal("generation must bump")
	}
}

func TestUpsertPreservesRichCatalog(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "workbuddy", Region: "cn"})
	p.MergeCatalog("a", []providers.ModelInfo{{
		PublicModel: "glm-5.3", NativeModel: "glm-5.3",
		Capabilities: providers.ModelCapabilities{Images: true, ContextWindow: 128000},
	}}, "2.1.0", "workbuddy-cn")
	p.Upsert(Item{ID: "a", Provider: "workbuddy", Region: "cn", RuntimeState: "ready"})
	item, ok := p.ByID("a")
	if !ok || len(item.Catalog) != 1 || item.Catalog[0].Capabilities.ContextWindow != 128000 {
		t.Fatalf("rich catalog wiped on Upsert: %+v", item.Catalog)
	}
	if item.CatalogClientVersion != "2.1.0" || item.CatalogVersionChannel != "workbuddy-cn" {
		t.Fatalf("catalog identity wiped: %q/%q", item.CatalogClientVersion, item.CatalogVersionChannel)
	}
}

func TestExpireCatalogsClearsModelsAt(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "workbuddy", Region: "cn"})
	p.MergeCatalog("a", []providers.ModelInfo{{PublicModel: "m", NativeModel: "m"}}, "1.0.0", "workbuddy-cn")
	if n := p.ExpireCatalogs("workbuddy-cn"); n != 1 {
		t.Fatalf("expired=%d", n)
	}
	item, _ := p.ByID("a")
	if !item.ModelsAt.IsZero() {
		t.Fatalf("ModelsAt=%v", item.ModelsAt)
	}
	if item.CatalogClientVersion != "1.0.0" {
		t.Fatal("expire must keep last successful snapshot identity")
	}
	// Unrelated channel is a no-op.
	item.ModelsAt = time.Now()
	p.Upsert(item)
	if n := p.ExpireCatalogs("kimi"); n != 0 {
		t.Fatalf("unrelated expire=%d", n)
	}
}
