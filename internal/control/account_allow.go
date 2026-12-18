package control

import (
	"github.com/caigee-cmd/cli2api/internal/executor"
)

// AccountModelAllowsFromPool projects live pool members without an Items()
// clone. Catalog / Models / EnabledModels / ProvenModels are shared immutable
// snapshots (pool copy-on-write / wholesale replace before mutation).
func AccountModelAllowsFromPool(pool *executor.Pool) []AccountModelAllow {
	if pool == nil {
		return nil
	}
	out := make([]AccountModelAllow, 0, pool.Counts().Items)
	pool.ForEach(func(item executor.Item) bool {
		out = append(out, accountModelAllowFromItem(item))
		return true
	})
	return out
}

func accountModelAllowFromItem(item executor.Item) AccountModelAllow {
	return AccountModelAllow{
		AccountID:            item.ID,
		Provider:             item.Provider,
		Region:               item.Region,
		ModelsRestricted:     item.ModelsRestricted,
		EnabledModels:        item.EnabledModels,
		Catalog:              item.Catalog,
		CatalogClientVersion: item.CatalogClientVersion,
		Models:               item.Models,
		ModelsAt:             item.ModelsAt,
		ProvenModels:         item.ProvenModels,
	}
}
