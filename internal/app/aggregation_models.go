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
	return control.AggregationKeyModelsWithRegionalMembers(ctx, lister, models, identity.AllowedProviders, func() []map[string]any {
		return control.GatewayAggregationMembers(a.accountModelAllows(), identity)
	})
}

func (a *App) mergeGatewayAggregationModels(ctx context.Context, r *http.Request, models []map[string]any) []map[string]any {
	if a.Control == nil {
		return models
	}
	identity := a.requestIdentity(r)
	return control.MergeAggregationModelsWithRegionalMembers(ctx, a.Control.Aggregations, models, identity.AllowedProviders, func() []map[string]any {
		return control.GatewayAggregationMembers(a.accountModelAllows(), identity)
	})
}
