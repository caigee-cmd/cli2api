package route

import "testing"

func admissible(id string, aggPriority int) Candidate {
	return Candidate{ID: id, AggPriority: aggPriority, Ready: true, DownUntilOK: true, HasModel: true}
}

// Canvas priority consumes candidates in (AggPriority asc, ID asc) order, so an
// input that already is in that order must pass through without a copy and an
// unordered input must be sorted into it. Every other strategy keeps plain ID
// order.
func TestFilterCandidatesUsesStrategyOrder(t *testing.T) {
	ordered := []Candidate{admissible("b", 0), admissible("a", 1)}

	out := filterCandidates(Query{Strategy: StrategyAggPriority}, ordered)
	if len(out) != 2 || &out[0] != &ordered[0] {
		t.Fatalf("ordered agg-priority candidates must pass through without a copy, got %+v", out)
	}

	shuffled := []Candidate{admissible("a", 1), admissible("b", 0)}
	out = filterCandidates(Query{Strategy: StrategyAggPriority}, shuffled)
	if len(out) != 2 || out[0].ID != "b" || out[1].ID != "a" {
		t.Fatalf("agg-priority order = %+v, want [b a]", out)
	}

	out = filterCandidates(Query{Strategy: StrategyWRR}, shuffled)
	if len(out) != 2 || out[0].ID != "a" || out[1].ID != "b" {
		t.Fatalf("weighted order = %+v, want [a b]", out)
	}

	// A filtered subset keeps the strategy order of the survivors.
	mixed := []Candidate{
		admissible("c", 2),
		{ID: "cooling", AggPriority: 0, Ready: true, HasModel: true},
		admissible("a", 1),
		admissible("b", 0),
	}
	out = filterCandidates(Query{Strategy: StrategyAggPriority}, mixed)
	if len(out) != 3 || out[0].ID != "b" || out[1].ID != "a" || out[2].ID != "c" {
		t.Fatalf("filtered agg-priority order = %+v, want [b a c]", out)
	}
}

// The top tier stays a contiguous prefix for input the pool already ordered.
func TestSelectStatefulAggPriorityKeepsPoolOrder(t *testing.T) {
	items := []Candidate{admissible("b", 0), admissible("a", 0), admissible("late", 3)}
	got, err := SelectStateful(Query{Model: "m", Strategy: StrategyAggPriority}, items, &State{AdaptiveRoll: 0})
	if err != nil {
		t.Fatal(err)
	}
	if got.AggPriority != 0 {
		t.Fatalf("pick = %+v, want a top-tier candidate", got)
	}
}

func TestCandidateRegionShapeKeepsNormalizedIdentity(t *testing.T) {
	crossProvider, singleRegion, firstRegion := candidateRegionShape([]Candidate{
		{ID: "a", Provider: " QODER ", Region: "gl"},
		{ID: "b", Provider: "qoder", Region: "global"},
	})
	if crossProvider || !singleRegion || firstRegion != "global" {
		t.Fatalf("shape = (%v, %v, %q), want (false, true, global)", crossProvider, singleRegion, firstRegion)
	}

	crossProvider, singleRegion, _ = candidateRegionShape([]Candidate{
		{ID: "a", Provider: "qoder", Region: "global"},
		{ID: "b", Provider: "workbuddy", Region: "global"},
	})
	if !crossProvider || !singleRegion {
		t.Fatalf("cross-provider shape = (%v, %v), want (true, true)", crossProvider, singleRegion)
	}
}
