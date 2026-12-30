package app

import (
	"context"
	"time"

	"github.com/caigee-cmd/cli2api/internal/adapters/qoder"
	"github.com/caigee-cmd/cli2api/internal/control"
)

var ErrWorkerNotWarm = qoder.ErrWorkerNotWarm

func WaitForWorkerAuthManager(ctx context.Context, lookup func() (string, bool), proxyAPIKey string, timeout, interval time.Duration) (string, error) {
	return qoder.WaitForAuthManager(ctx, lookup, proxyAPIKey, timeout, interval)
}

func EntryModelRegions(entry map[string]any) []string { return control.EntryModelRegions(entry) }

// accountCatalogSnapshot projects Pool L0 into the shared allow/catalog shape.
func (a *App) accountCatalogSnapshot() []control.AccountModelAllow {
	if a == nil {
		return nil
	}
	return control.AccountModelAllowsFromPool(a.Pool)
}

// refreshCatalogL0 wires control's refresh callback to runtime. Empty
// accountIDs means the whole pool; force distinguishes an operator refresh from
// automatic refreshes that must honor per-account failure backoff.
func (a *App) refreshCatalogL0(ctx context.Context, accountIDs []string, force bool) error {
	if a == nil || a.Manager == nil {
		return nil
	}
	return a.Manager.RefreshAccountCatalogsForced(ctx, accountIDs, force)
}

// FetchDisplayModelsFor is the test/compat alias for the merged L1 projection.
func (a *App) FetchDisplayModelsFor(refresh bool, accountID string) ([]map[string]any, error) {
	return a.FetchDisplayModelsForMode(refresh, accountID, control.CatalogModeMerge)
}

// FetchDisplayModelsForMode projects L1 from Pool L0 (after an optional refresh).
func (a *App) FetchDisplayModelsForMode(refresh bool, accountID string, mode control.CatalogMode) ([]map[string]any, error) {
	return a.fetchDisplayModels(refresh, accountID, mode)
}
