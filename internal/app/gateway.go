package app

import (
	"context"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/control"
	apigateway "github.com/caigee-cmd/cli2api/internal/gateway"
)

func (a *App) newGateway() *apigateway.Handler {
	if a == nil {
		return &apigateway.Handler{}
	}
	h := &apigateway.Handler{
		Executor:             a.Executor,
		Pool:                 a.Pool,
		Recorder:             a.Recorder,
		CrossProviderPool:    &a.CrossProviderModelPool,
		MaxRequestBodyBytes:  a.Cfg.MaxRequestBodyBytes,
		MaxInflatedBodyBytes: a.Cfg.MaxInflatedBodyBytes,
		ResponseStates:       a.responseStates,
		RequestedAccount:     a.RequestedAccount,
		OnRequest:            a.noteGatewayRequest,
		FilterModels:         a.filterModelsForIdentity,
		DecorateModels: func(r *http.Request, models []map[string]any) []map[string]any {
			ctx := context.Background()
			if r != nil {
				ctx = r.Context()
			}
			return a.decorateModelsWithContext(ctx, models)
		},
		Models: func(refresh bool, accountID string) ([]map[string]any, error) {
			return a.fetchDisplayModels(refresh, accountID, control.CatalogModeMerge)
		},
		MergeAggregationModels: func(ctx context.Context, models []map[string]any) []map[string]any {
			if a.Control == nil {
				return models
			}
			return control.MergeAggregationModels(ctx, a.Control.Aggregations, models)
		},
		AggregationKeyModels: a.aggregationKeyModels,
		CatalogStatus: func() map[string]any {
			if a.Control == nil || a.Control.Catalog == nil {
				return nil
			}
			status := a.Control.Catalog.Status()
			// The public listing reports freshness only: a scoped API key must not
			// read another provider's upstream error text. The console endpoint
			// carries the details.
			return map[string]any{
				"synced_at": status.SyncedAt,
				"stale":     status.Stale,
			}
		},
	}
	if a.Control != nil {
		h.ModelContexts = a.Control.Settings
		h.Aggregations = a.Control.Aggregations
	}
	if a.Manager != nil {
		h.Catalogs = a.Manager
		h.AfterAccountUse = a.Manager.RefreshFEFOQuotaAfterUse
	}
	if a.Recorder != nil {
		h.Logs = a.Recorder
	}
	h.Admission = a.Admission
	return h
}

func (a *App) gatewayHandler() *apigateway.Handler {
	if a == nil {
		return &apigateway.Handler{}
	}
	if a.Gateway == nil {
		a.Gateway = a.newGateway()
	}
	return a.Gateway
}
