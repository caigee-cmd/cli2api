package app

import (
	"context"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/control"
)

// aggregationKeyModels is the final /v1/models view for an aggregation key:
// enabled logical model-pool entries plus the provider-neutral account aliases
// the key can reach. Real catalog rows never appear, so the client cannot see
// which provider serves a name. Routing is unchanged and still resolves both
// kinds through the account pool / aggregation plan.
func (a *App) aggregationKeyModels(ctx context.Context, r *http.Request, models []map[string]any) []map[string]any {
	if a == nil {
		return models
	}
	identity := a.requestIdentity(r)
	if !identity.ModelAggregation {
		return models
	}
	var lister control.AggregationLister
	if a.Control != nil && a.Control.Aggregations != nil {
		lister = a.Control.Aggregations
	}
	return control.AggregationKeyModelEntries(ctx, lister, models, identity, a.accountModelAllows())
}
