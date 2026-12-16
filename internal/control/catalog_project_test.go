package control

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestProjectModelsMergeDedupsPublicIDAndUnionsRegions(t *testing.T) {
	pool := []AccountModelAllow{
		{AccountID: "a", Provider: "workbuddy", Region: "cn", Catalog: []providers.ModelInfo{
			{PublicModel: "glm-5.3", NativeModel: "glm-5.3", Capabilities: providers.ModelCapabilities{Images: true}},
		}},
		{AccountID: "b", Provider: "workbuddy", Region: "global", Catalog: []providers.ModelInfo{
			{PublicModel: "glm-5.3", NativeModel: "glm-5.3", Capabilities: providers.ModelCapabilities{Images: true}},
		}},
	}
	merged := ProjectModels(pool, "", CatalogModeMerge)
	if len(merged) != 1 {
		t.Fatalf("merged=%d", len(merged))
	}
	regions := EntryModelRegions(merged[0])
	if len(regions) != 2 {
		t.Fatalf("regions=%v", regions)
	}
	expanded := ProjectModels(pool, "", CatalogModeExpand)
	if len(expanded) != 2 {
		t.Fatalf("expanded=%d", len(expanded))
	}
}

func TestProjectModelsRequiresEveryRegionToDeclareImages(t *testing.T) {
	pool := []AccountModelAllow{
		{AccountID: "a", Provider: "workbuddy", Region: "cn", Catalog: []providers.ModelInfo{
			{PublicModel: "vision", NativeModel: "vision", Capabilities: providers.ModelCapabilities{Images: true}},
		}},
		{AccountID: "b", Provider: "workbuddy", Region: "global", Catalog: []providers.ModelInfo{
			{PublicModel: "vision", NativeModel: "vision"},
		}},
	}
	merged := ProjectModels(pool, "", CatalogModeMerge)
	if len(merged) != 1 {
		t.Fatalf("merged=%d", len(merged))
	}
	if merged[0]["supports_images"] != false {
		t.Fatalf("mixed regions must merge to supports_images=false: %#v", merged[0])
	}
}

func TestProjectModelsUnknownAccountEmpty(t *testing.T) {
	pool := []AccountModelAllow{{AccountID: "wb-1", Provider: "workbuddy", Region: "cn", Models: []string{"a"}}}
	if got := ProjectModels(pool, "missing", CatalogModeMerge); len(got) != 0 {
		t.Fatalf("got=%v", got)
	}
}

func TestProjectModelsSameL0AsRoutingIDs(t *testing.T) {
	pool := []AccountModelAllow{{
		AccountID: "q1",
		Provider:  "qoder",
		Region:    "cn",
		Catalog: []providers.ModelInfo{{
			PublicModel: "qwen3.8-flash", NativeModel: "qfmodel", DisplayName: "Qwen",
			Capabilities: providers.ModelCapabilities{Images: true, Reasoning: true},
		}},
		Models: []string{"qwen3.8-flash", "qfmodel", "Qwen"},
	}}
	got := ProjectModels(pool, "q1", CatalogModeMerge)
	if len(got) != 1 {
		t.Fatalf("got=%d", len(got))
	}
	if id, _ := got[0]["id"].(string); id != "qwen3.8-flash" {
		t.Fatalf("id=%v", got[0]["id"])
	}
	if _, ok := got[0]["supports_images"]; !ok {
		t.Fatal("expected supports_images from rich L0")
	}
}
