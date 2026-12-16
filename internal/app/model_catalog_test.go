package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func TestCatalogUpstreamViewIsConsoleOnly(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{
		ID: "a1", Provider: "qoder", Region: "global",
		Models:           []string{"glm-5.2", "swe-2"},
		EnabledModels:    []string{"glm-5.2"},
		ModelsRestricted: true,
		ModelAliases:     map[string]string{"fast": "glm-5.2"},
	})
	application := &App{Pool: pool}
	catalog := func() []map[string]any {
		return []map[string]any{
			{"id": "glm-5.2", "provider": "qoder", "region": "global"},
			{"id": "swe-2", "provider": "qoder", "region": "global"},
		}
	}
	request := func(query string, identity *auth.Identity) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/api/models"+query, nil)
		if identity != nil {
			r = r.WithContext(auth.WithIdentity(r.Context(), *identity))
		}
		return r
	}
	modelIDs := func(list []map[string]any) map[string]bool {
		got := make(map[string]bool, len(list))
		for _, entry := range list {
			if id, _ := entry["id"].(string); id != "" {
				got[id] = true
			}
		}
		return got
	}

	// Console sessions may read the raw provider catalog even when enabled_models
	// restricts the account.
	console := modelIDs(application.filterModelsForIdentity(request("?catalog=upstream", nil), catalog()))
	if !console["glm-5.2"] || !console["swe-2"] {
		t.Fatalf("console upstream catalog = %v, want both models", console)
	}
	// The default console view still applies the allowlist.
	allowed := modelIDs(application.filterModelsForIdentity(request("", nil), catalog()))
	if !allowed["glm-5.2"] || allowed["swe-2"] {
		t.Fatalf("console allowed catalog = %v, want only glm-5.2", allowed)
	}
	// Gateway API keys share this filter through /v1/models: catalog=upstream
	// must never bypass their allowlist.
	key := auth.Identity{Kind: auth.KindKey, AllowedProviders: []string{"qoder"}}
	keyView := modelIDs(application.filterModelsForIdentity(request("?catalog=upstream", &key), catalog()))
	if !keyView["glm-5.2"] || keyView["swe-2"] {
		t.Fatalf("gateway key catalog = %v, upstream view leaked through /v1/models", keyView)
	}
	// Aggregation-only keys reach the same filter with a grant that names no
	// real provider; catalog=upstream must not turn their list into the full
	// raw provider catalog.
	aggregation := auth.Identity{Kind: auth.KindKey, AllowedProviders: []string{accounts.AggregationProvider}, ModelAggregation: true}
	aggregationView := modelIDs(application.filterModelsForIdentity(request("?catalog=upstream", &aggregation), catalog()))
	if !aggregationView["glm-5.2"] || aggregationView["swe-2"] {
		t.Fatalf("aggregation key catalog = %v, raw upstream rows leaked through /v1/models", aggregationView)
	}
}
