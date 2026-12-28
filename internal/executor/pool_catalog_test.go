package executor

import (
	"strings"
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
	// Free spellings cover public/native/display; paid models stay out; canonical
	// duplicates collapse (supersedes the old FreeCatalogIDs helper).
	if len(item.FreeModels) != 1 || item.FreeModels[0] != "glm-5.3" {
		t.Fatalf("FreeModels=%v, want [glm-5.3]", item.FreeModels)
	}
	if p.CatalogGeneration() <= before {
		t.Fatal("generation must bump")
	}
}

func TestMergeCatalogFreeModelsDedupesSpellings(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "a", Provider: "qoder", Region: "cn"})
	p.MergeCatalog("a", []providers.ModelInfo{
		{PublicModel: "free-a", NativeModel: "free-a-native", DisplayName: "Free A", Free: true},
		{PublicModel: "paid-b", NativeModel: "paid-b-native", DisplayName: "Paid B"},
		{PublicModel: "Free-A", NativeModel: "free-a", Free: true}, // canonical dup of free-a
	}, "", "")
	item, ok := p.ByID("a")
	if !ok {
		t.Fatal("missing account")
	}
	// Display "Free A" canonicalizes to free-a, so only public + distinct native remain.
	if len(item.FreeModels) != 2 || item.FreeModels[0] != "free-a" || item.FreeModels[1] != "free-a-native" {
		t.Fatalf("FreeModels=%v, want [free-a free-a-native]", item.FreeModels)
	}
	for _, id := range item.FreeModels {
		if strings.Contains(id, "paid") {
			t.Fatalf("paid spelling leaked into FreeModels: %v", item.FreeModels)
		}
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

func TestMergeCatalogPreservesOnlyDeclaredAutoModel(t *testing.T) {
	p := NewPool(nil, nil)
	p.Upsert(Item{ID: "declared", Provider: "qoder", Region: "global"})
	p.Upsert(Item{ID: "concrete", Provider: "codearts"})
	p.Upsert(Item{ID: "display-only", Provider: "workbuddy", Region: "cn"})
	p.MergeCatalog("declared", []providers.ModelInfo{
		{PublicModel: "auto", NativeModel: "auto", DisplayName: "Auto", Free: true},
		{PublicModel: "qwen3.8-max", NativeModel: "qmodel_38max"},
	}, "", "")
	p.MergeCatalog("concrete", []providers.ModelInfo{{PublicModel: "GLM-5.2", NativeModel: "GLM-5.2"}}, "", "")
	p.MergeCatalog("display-only", []providers.ModelInfo{{PublicModel: "default-model", NativeModel: "default-model", DisplayName: "Auto"}}, "", "")

	declared, _ := p.ByID("declared")
	if len(declared.Catalog) != 2 || CanonicalModelID(declared.Catalog[0].PublicModel) != "auto" || !itemHasCatalogModel(declared, "auto") {
		t.Fatalf("declared auto catalog was dropped: catalog=%v models=%v", declared.Catalog, declared.Models)
	}
	if got := AccountModelID(declared, "auto"); got != "auto" {
		t.Fatalf("declared auto rewrite = %q, want auto", got)
	}
	for _, model := range declared.FreeModels {
		if CanonicalModelID(model) == "auto" {
			t.Fatalf("auto leaked into FreeModels: %v", declared.FreeModels)
		}
	}
	concrete, _ := p.ByID("concrete")
	if itemHasCatalogModel(concrete, "auto") || AccountModelID(concrete, "auto") != "GLM-5.2" {
		t.Fatalf("undeclared auto changed concrete routing: models=%v", concrete.Models)
	}
	displayOnly, _ := p.ByID("display-only")
	if itemHasCatalogModel(displayOnly, "auto") || AccountModelID(displayOnly, "auto") != "default-model" {
		t.Fatalf("display label declared auto: models=%v", displayOnly.Models)
	}
}
