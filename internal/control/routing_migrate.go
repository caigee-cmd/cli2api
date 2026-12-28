package control

import "context"

// AggregationStrategyMigrator rewrites legacy/removed aggregation strategy
// values onto the hard-cut vocabulary. *store.Store implements it.
type AggregationStrategyMigrator interface {
	MigrateAggregationStrategies(ctx context.Context) (int, error)
}

// MigrateAggregationStrategies runs the one-shot hard-cut rewrite when the
// store supports it. Nil migrator is a no-op (tests with stubs).
func MigrateAggregationStrategies(ctx context.Context, store AggregationStrategyMigrator) (int, error) {
	if store == nil {
		return 0, nil
	}
	return store.MigrateAggregationStrategies(ctx)
}
