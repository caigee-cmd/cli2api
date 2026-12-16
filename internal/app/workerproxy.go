package app

import (
	"context"
	"time"

	"github.com/caigee-cmd/cli2api/internal/control"
	"github.com/caigee-cmd/cli2api/internal/providers/qoder"
)

var ErrWorkerNotWarm = qoder.ErrWorkerNotWarm

func WaitForWorkerAuthManager(ctx context.Context, lookup func() (string, bool), timeout, interval time.Duration) (string, error) {
	return qoder.WaitForAuthManager(ctx, lookup, timeout, interval)
}

func EntryModelRegions(entry map[string]any) []string { return control.EntryModelRegions(entry) }

// accountCatalogSnapshot projects Pool L0 into the shared allow/catalog shape.
func (a *App) accountCatalogSnapshot() []control.AccountModelAllow {
	if a == nil {
		return nil
	}
	return control.AccountModelAllowsFromPool(a.Pool)
}

// refreshCatalogL0 forces runtime to rewrite Pool L0. Empty accountIDs refreshes all.
func (a *App) refreshCatalogL0(ctx context.Context, accountIDs []string) error {
	if a == nil || a.Manager == nil {
		return nil
	}
	return a.Manager.RefreshAccountCatalogs(ctx, accountIDs)
}

// FetchDisplayModelsFor is the test/compat alias for the merged L1 projection.
func (a *App) FetchDisplayModelsFor(refresh bool, accountID string) ([]map[string]any, error) {
	return a.FetchDisplayModelsForMode(refresh, accountID, control.CatalogModeMerge)
}

// FetchDisplayModelsForMode projects L1 from Pool L0 (after an optional refresh).
func (a *App) FetchDisplayModelsForMode(refresh bool, accountID string, mode control.CatalogMode) ([]map[string]any, error) {
	return a.fetchDisplayModels(refresh, accountID, mode)
}

// FetchWorkerModelsFor keeps the historical api-test name; prefer FetchDisplayModelsFor.
func (a *App) FetchWorkerModelsFor(refresh bool, accountID string) ([]map[string]any, error) {
	return a.FetchDisplayModelsFor(refresh, accountID)
}

// FetchWorkerModelsForMode keeps the historical api-test name.
func (a *App) FetchWorkerModelsForMode(refresh bool, accountID string, mode control.CatalogMode) ([]map[string]any, error) {
	return a.FetchDisplayModelsForMode(refresh, accountID, mode)
}
