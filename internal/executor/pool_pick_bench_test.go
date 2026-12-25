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
