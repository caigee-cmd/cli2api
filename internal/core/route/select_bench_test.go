package route_test

import (
	"fmt"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/route"
)

func BenchmarkSelectWRR(b *testing.B) {
	items := make([]route.Candidate, 32)
	for i := range items {
		items[i] = route.Candidate{
			ID: fmt.Sprintf("a%02d", i), Provider: "qoder", Ready: true,
			DownUntilOK: true, HasModel: true, Priority: 1 + (i % 5),
		}
	}
	q := route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyWRR}
	st := &route.State{Counters: map[string]int64{}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := route.SelectStateful(q, items, st); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSelectFEFO(b *testing.B) {
	items := make([]route.Candidate, 32)
	base := int64(1_700_000_000)
	for i := range items {
		items[i] = route.Candidate{
			ID: fmt.Sprintf("a%02d", i), Provider: "workbuddy", ProviderFamily: "workbuddy",
			Ready: true, DownUntilOK: true, HasModel: true, Priority: 1,
			FEFOExpiry: base + int64(i%4)*86400,
		}
	}
	q := route.Query{Provider: "workbuddy", Model: "m", Strategy: route.StrategyFEFO}
	st := &route.State{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := route.SelectStateful(q, items, st); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSelectRoundRobin(b *testing.B) {
	items := make([]route.Candidate, 32)
	for i := range items {
		items[i] = route.Candidate{
			ID: fmt.Sprintf("a%02d", i), Provider: "qoder", Ready: true,
			DownUntilOK: true, HasModel: true, Priority: 1,
		}
	}
	q := route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyRoundRobin}
	st := &route.State{}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := route.SelectStateful(q, items, st); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSelectAdaptive(b *testing.B) {
	items := make([]route.Candidate, 32)
	for i := range items {
		items[i] = route.Candidate{
			ID: fmt.Sprintf("a%02d", i), Provider: "qoder", Ready: true,
			DownUntilOK: true, HasModel: true, Priority: 1 + (i % 3),
			InFlight: i % 4, MaxInFlight: 8,
			Adaptive: &route.AdaptiveSample{ErrorEMA: 0.05, LatencyEMA: 120 + float64(i), Samples: 10, Fresh: true},
		}
	}
	q := route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyAdaptive}
	st := &route.State{AdaptiveRoll: 0.42}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		st.AdaptiveRoll = float64(i%1000) / 1000
		if _, err := route.SelectStateful(q, items, st); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSelectLeastBusy(b *testing.B) {
	items := make([]route.Candidate, 32)
	for i := range items {
		items[i] = route.Candidate{
			ID: fmt.Sprintf("a%02d", i), Provider: "qoder", Ready: true,
			DownUntilOK: true, HasModel: true, Priority: 1, InFlight: i % 5, MaxInFlight: 10,
		}
	}
	q := route.Query{Provider: "qoder", Model: "m", Strategy: route.StrategyLeastBusy}
	st := &route.State{LastID: "a00"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := route.SelectStateful(q, items, st); err != nil {
			b.Fatal(err)
		}
	}
}
