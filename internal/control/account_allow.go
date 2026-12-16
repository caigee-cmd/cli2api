package control

import (
	"github.com/caigee-cmd/cli2api/internal/executor"
)

// AccountModelAllowsFromItems projects Pool items into the shared allow /
// catalog shape used by L1 projection, L2 filters, and coverage reports.
func AccountModelAllowsFromItems(items []executor.Item) []AccountModelAllow {
	if len(items) == 0 {
		return nil
	}
	out := make([]AccountModelAllow, 0, len(items))
	for _, item := range items {
		out = append(out, AccountModelAllow{
			AccountID:            item.ID,
			Provider:             item.Provider,
			Region:               item.Region,
			ModelsRestricted:     item.ModelsRestricted,
			EnabledModels:        item.EnabledModels,
			ProvenModels:         item.ProvenModels,
			Catalog:              item.Catalog,
			CatalogClientVersion: item.CatalogClientVersion,
			Models:               item.Models,
			ModelsAt:             item.ModelsAt,
		})
	}
	return out
}

// AccountModelAllowsFromPool is the Pool convenience wrapper.
func AccountModelAllowsFromPool(pool *executor.Pool) []AccountModelAllow {
	if pool == nil {
		return nil
	}
	return AccountModelAllowsFromItems(pool.Items())
}
