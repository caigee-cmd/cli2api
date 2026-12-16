package control

import (
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestAccountModelAllowsFromItemsCopiesL0(t *testing.T) {
	at := time.Now()
	got := AccountModelAllowsFromItems([]executor.Item{{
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
