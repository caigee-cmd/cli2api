package control

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/store"
)

func TestEnsureRoutingStrategyMigratesLegacyValues(t *testing.T) {
	st, err := store.OpenStore(filepath.Join(t.TempDir(), "routing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if err := st.SetSecret(ctx, routingStrategySecret, "least-quota-first"); err != nil {
		t.Fatal(err)
	}
	got, err := EnsureRoutingStrategy(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if got != accounts.RoutingStrategyFEFO {
		t.Fatalf("migrated strategy = %q, want fefo", got)
	}
	raw, ok, err := st.GetSecret(ctx, routingStrategySecret)
	if err != nil || !ok || raw != accounts.RoutingStrategyFEFO {
		t.Fatalf("persisted secret = %q ok=%v err=%v", raw, ok, err)
	}

	if err := st.SetSecret(ctx, routingStrategySecret, "round-robin"); err != nil {
		t.Fatal(err)
	}
	got, err = EnsureRoutingStrategy(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if got != accounts.RoutingStrategyWeightedRoundRobin {
		t.Fatalf("round-robin migrate = %q", got)
	}
}

func TestMigrateAggregationStrategiesRewritesRows(t *testing.T) {
	st, err := store.OpenStore(filepath.Join(t.TempDir(), "agg-migrate.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	created, err := st.InsertAggregation(ctx, accounts.Aggregation{
		ID: "legacy-quota", Name: "legacy", Enabled: true,
		Strategy:       accounts.AggregationWeightedRoundRobin,
		AllowFallbacks: true, MaxAttempts: 2,
		Members: []accounts.AggregationMember{{Provider: "qoder", Model: "m1", Priority: 1, Weight: 50}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx, `UPDATE aggregation_models SET strategy = ? WHERE id = ?`,
		"most-quota-first", created.ID); err != nil {
		t.Fatal(err)
	}
	n, err := MigrateAggregationStrategies(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("changed=%d, want 1", n)
	}
	got, err := st.GetAggregation(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Strategy != accounts.AggregationFEFOStrategy {
		t.Fatalf("strategy=%q, want fefo", got.Strategy)
	}
}
