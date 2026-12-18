package control

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func accountModelAllowsFromItemsForTest(items []executor.Item) []AccountModelAllow {
	if len(items) == 0 {
		return nil
	}
	out := make([]AccountModelAllow, 0, len(items))
	for _, item := range items {
		out = append(out, accountModelAllowFromItem(item))
	}
	return out
}

func TestAccountModelAllowsFromItemsCopiesL0(t *testing.T) {
	at := time.Now()
	got := accountModelAllowsFromItemsForTest([]executor.Item{{
		ID: "a1", Provider: "qoder", Region: "cn",
		ModelsRestricted: true, EnabledModels: []string{"glm-5.2"},
		ProvenModels: []string{"proven"},
		Catalog: []providers.ModelInfo{{
			PublicModel: "glm-5.2", NativeModel: "glm-5.2",
			Capabilities: providers.ModelCapabilities{Images: true},
		}},
		CatalogClientVersion: "1.2.3",
		Models:               []string{"glm-5.2"},
		ModelsAt:             at,
	}})
	if len(got) != 1 {
		t.Fatalf("len=%d", len(got))
	}
	row := got[0]
	if row.AccountID != "a1" || row.CatalogClientVersion != "1.2.3" || len(row.Catalog) != 1 {
		t.Fatalf("row=%+v", row)
	}
	if !row.Catalog[0].Capabilities.Images || row.ModelsAt != at {
		t.Fatalf("L0 fields lost: %+v", row)
	}
}

func TestAccountModelAllowsFromPoolProjectsViaForEach(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	at := time.Now()
	pool.Upsert(executor.Item{
		ID: "a1", Provider: "qoder", Region: "cn",
		ModelsRestricted: true, EnabledModels: []string{"glm-5.2"},
		ProvenModels: []string{"proven"},
		Catalog: []providers.ModelInfo{{
			PublicModel: "glm-5.2", NativeModel: "glm-5.2",
			Capabilities: providers.ModelCapabilities{Images: true},
		}},
		CatalogClientVersion: "1.2.3",
		Models:               []string{"glm-5.2"},
		ModelsAt:             at,
		// Cooldown maps must not be required for the allow projection; ForEach
		// skips Items()-style deep clones of these.
		ModelDownUntil: map[string]time.Time{"glm-5.2": at.Add(time.Hour)},
	})
	got := AccountModelAllowsFromPool(pool)
	if len(got) != 1 {
		t.Fatalf("len=%d", len(got))
	}
	row := got[0]
	if row.AccountID != "a1" || row.CatalogClientVersion != "1.2.3" || len(row.Catalog) != 1 {
		t.Fatalf("row=%+v", row)
	}
	if !row.Catalog[0].Capabilities.Images || row.ModelsAt != at {
		t.Fatalf("L0 fields lost: %+v", row)
	}
	if len(row.ProvenModels) != 1 || row.ProvenModels[0] != "proven" {
		t.Fatalf("ProvenModels=%v", row.ProvenModels)
	}
	// ProvenModels shares the immutable snapshot header (same as Catalog /
	// Models); MarkOK publishes a replacement slice via copy-on-write.
	var liveProven *string
	pool.ForEach(func(item executor.Item) bool {
		if item.ID == "a1" && len(item.ProvenModels) > 0 {
			liveProven = &item.ProvenModels[0]
		}
		return false
	})
	if liveProven == nil || &row.ProvenModels[0] != liveProven {
		t.Fatal("ProvenModels should share the live pool slice header")
	}
	pool.MarkOK("a1", "new-proven")
	after, ok := pool.ByID("a1")
	if !ok || len(after.ProvenModels) != 2 {
		t.Fatalf("live ProvenModels after MarkOK: ok=%v %v", ok, after.ProvenModels)
	}
	if len(row.ProvenModels) != 1 || row.ProvenModels[0] != "proven" {
		t.Fatalf("prior ProvenModels snapshot mutated: %v", row.ProvenModels)
	}
}
