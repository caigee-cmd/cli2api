package app

import (
	"context"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/control"
)

// aggregationKeyModels is the final /v1/models view for an aggregation key:
// only enabled logical model-pool entries. Real catalog rows never appear, so
// the client cannot see which provider serves a name. Routing still resolves
// each logical ID through its aggregation plan and the account pool.
func (a *App) aggregationKeyModels(ctx context.Context, r *http.Request, models []map[string]any) []map[string]any {
	if a == nil {
		return []map[string]any{}
	}
	identity := a.requestIdentity(r)
	if !identity.ModelAggregation {
		return models
	}
	var lister control.AggregationLister
	if a.Control != nil {
		lister = a.Control.Aggregations
	}
	return control.AggregationKeyModels(ctx, lister, models, identity.AllowedProviders)
}
