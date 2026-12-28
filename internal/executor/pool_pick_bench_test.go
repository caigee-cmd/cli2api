package executor

import (
	"fmt"
	"testing"
)

func benchPickRoutePool(n int) *Pool {
	p := NewPool(nil, nil)
	for i := 0; i < n; i++ {
		p.Upsert(Item{
			ID:       fmt.Sprintf("acc-%02d", i),
			URL:      fmt.Sprintf("http://localhost/%d", i),
			Provider: "qoder",
			Region:   "global",
			Models:   []string{"glm-5.3"},
		})
	}
	return p
}

func BenchmarkPickRouteRoundRobin(b *testing.B) {
	p := benchPickRoutePool(64)
	q := RouteQuery{PublicModel: "glm-5.3", ProviderFilter: "qoder"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := p.PickRoute(q); !ok {
			b.Fatal("expected pick")
		}
	}
}

func BenchmarkPickRoutePreferAccount(b *testing.B) {
	p := benchPickRoutePool(64)
	q := RouteQuery{PublicModel: "glm-5.3", ProviderFilter: "qoder", PreferAccount: "acc-31"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if item, ok := p.PickRoute(q); !ok || item.ID != "acc-31" {
			b.Fatalf("expected pinned pick, got %+v ok=%v", item, ok)
		}
	}
}

func BenchmarkPickRouteWeightedRoundRobin(b *testing.B) {
	p := benchPickRoutePool(64)
	p.SetRoutingStrategy(RoutingStrategyWeightedRoundRobin)
	for i := 0; i < 64; i++ {
		id := fmt.Sprintf("acc-%02d", i)
		item, _ := p.ByID(id)
		item.Weight = 1 + (i % 5)
		p.Upsert(item)
	}
	q := RouteQuery{PublicModel: "glm-5.3", ProviderFilter: "Qoder"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := p.PickRoute(q); !ok {
			b.Fatal("expected pick")
		}
	}
}

func BenchmarkPickRouteAdaptive(b *testing.B) {
	p := benchPickRoutePool(64)
	p.SetRoutingStrategy(RoutingStrategyAdaptive)
	q := RouteQuery{PublicModel: "glm-5.3", ProviderFilter: "qoder"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := p.PickRoute(q); !ok {
			b.Fatal("expected pick")
		}
	}
}

func TestPriorityResolverRunsOncePerReadyAccount(t *testing.T) {
	p := benchPickRoutePool(8)
	calls := map[string]int{}
	q := RouteQuery{PublicModel: "glm-5.3", StrategyOverride: AggregationStrategyPriority,
		PriorityResolver: func(item Item) int {
			calls[item.ID]++
			if item.ID == "acc-07" {
				return 0
			}
			return 1
		},
	}
	if got, ok := p.PickRoute(q); !ok || got.ID != "acc-07" || len(calls) != 8 {
		t.Fatalf("pick=%s calls=%v", got.ID, calls)
	}
	for id, count := range calls {
		if count != 1 {
			t.Fatalf("%s resolved %d times", id, count)
		}
	}
}

// Cover the cost of priority resolution, ordering and in-tier selection.
func BenchmarkPickRouteAggregationPriority(b *testing.B) {
	for _, n := range []int{8, 32, 128} {
		b.Run(fmt.Sprintf("accounts=%d", n), func(b *testing.B) {
			p := benchPickRoutePool(n)
			priority := make(map[string]int, n)
			for i := 0; i < n; i++ {
				priority[fmt.Sprintf("acc-%02d", i)] = i % 4
			}
			q := RouteQuery{
				PublicModel:      "glm-5.3",
				ProviderFilter:   "qoder",
				StrategyOverride: AggregationStrategyPriority,
				PriorityResolver: func(item Item) int { return priority[item.ID] },
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, ok := p.PickRoute(q); !ok {
					b.Fatal("expected pick")
				}
			}
		})
	}
}
