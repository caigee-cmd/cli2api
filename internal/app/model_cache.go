package app

import (
	"github.com/caigee-cmd/cli2api/internal/control"
)

func (a *App) fetchDisplayModels(refresh bool, accountID string, mode control.CatalogMode) ([]map[string]any, error) {
	if a == nil || a.Control == nil || a.Control.Catalog == nil {
		if a == nil {
			return nil, nil
		}
		return control.ProjectModels(control.AccountModelAllowsFromPool(a.Pool), accountID, mode), nil
	}
	return a.Control.Catalog.Get(refresh, accountID, mode)
}

// peekDisplayModels is memo-only. It never starts an L0 refresh.
func (a *App) peekDisplayModels(accountID string, mode control.CatalogMode) []map[string]any {
	if a == nil || a.Control == nil || a.Control.Catalog == nil {
		return nil
	}
	if models := a.Control.Catalog.Peek(accountID, mode); len(models) > 0 {
		return models
	}
	if mode == control.CatalogModeExpand {
		return a.Control.Catalog.Peek("", control.CatalogModeMerge)
	}
	return nil
}
