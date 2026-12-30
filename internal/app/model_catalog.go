package app

import (
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
)

func (a *App) RequestedAccount(r *http.Request) string { return endpoint.RequestedAccount(r) }

// catalogViewUpstream is the console query value for the raw provider catalog
// before enabled_models / key grants are applied. Everything else is the
// gateway-allowed view.
const catalogViewUpstream = "upstream"

func catalogView(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(r.URL.Query().Get("catalog")))
}

func (a *App) filterModelsForIdentity(r *http.Request, models []map[string]any) []map[string]any {
	identity := a.requestIdentity(r)
	allow := a.accountModelAllows()
	// Only console sessions may request the raw upstream view. Gateway API keys
	// share this filter through /v1/models, and ?catalog=upstream must never
	// bypass their provider grants or the provider-neutral aggregation list.
	upstream := catalogView(r) == catalogViewUpstream && identity.Console()
	if upstream {
		// L1: pure upstream. Proven / allowlists belong only on L2.
		return models
	}
	if !identity.ModelAggregation {
		models = control.EnsureProvenModels(models, allow)
	}
	models = control.FilterModelsByAccountAllow(models, identity, allow)
	models = control.FilterModelsForIdentity(identity, models)
	return models
}

func (a *App) filterGatewayCatalog(r *http.Request, models []map[string]any) []map[string]any {
	identity := a.requestIdentity(r)
	if catalogView(r) == catalogViewUpstream && identity.Console() {
		return models
	}
	return control.FilterGatewayCatalog(models, a.accountModelAllows(), identity)
}

// accountModelAllows is the routing allowlist the public model list consults.
func (a *App) accountModelAllows() []control.AccountModelAllow {
	return control.AccountModelAllowsFromPool(a.Pool)
}
