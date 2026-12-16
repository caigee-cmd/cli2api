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
	// Aggregation keys build their list from account aliases directly, so the
	// per-provider alias expansion would only be discarded work.
	if !identity.ModelAggregation {
		models = control.EnsureProvenModels(models, allow)
		models = control.ExpandModelAliases(models, allow)
	}
	// Upstream catalog is what each provider account can serve before operator
	// allowlists. Account pages and the provider ModelPicker use it so a
	// restricted enabled_models list can still be edited back open.
	if !upstream {
		models = control.FilterModelsByAccountAllow(models, identity, allow)
	}
	models = control.FilterModelsForIdentity(identity, models)
	if !upstream && !identity.ModelAggregation {
		models = control.AggregateModelEntries(models, identity, allow)
	}
	// Aggregation keys get their final provider-neutral list from
	// aggregationKeyModels after this filter: configured logical models first,
	// then account aliases. Returning the filtered catalog here keeps every
	// aggregation member available for that merge.
	return models
}

// accountModelAllows is the routing allowlist the public model list consults.
// It is read from the live pool, not the catalog cache, so saving "only
// selected models" hides those names on the next /v1/models without waiting
// for a catalog refresh.
func (a *App) accountModelAllows() []control.AccountModelAllow {
	if a == nil || a.Pool == nil {
		return nil
	}
	items := a.Pool.Items()
	if len(items) == 0 {
		return nil
	}
	out := make([]control.AccountModelAllow, 0, len(items))
	for _, item := range items {
		out = append(out, control.AccountModelAllow{
			AccountID:        item.ID,
			Provider:         item.Provider,
			Region:           item.Region,
			ModelsRestricted: item.ModelsRestricted,
			EnabledModels:    item.EnabledModels,
			Aliases:          item.ModelAliases,
			ProvenModels:     item.ProvenModels,
			Models:           item.Models,
			ModelsAt:         item.ModelsAt,
		})
	}
	return out
}
