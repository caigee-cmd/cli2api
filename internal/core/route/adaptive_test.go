package route_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/route"
)

func TestAdaptiveScoreDemotesErrorAndUtil(t *testing.T) {
	base := route.AdaptiveScore(10, 0, 0, nil, 0)
	bad := route.AdaptiveScore(10, 0, 0, &route.AdaptiveSample{ErrorEMA: 1, Samples: 5, Fresh: true}, 0)
	if !(bad < base) {
		t.Fatalf("error demotion: base=%v bad=%v", base, bad)
	}
	busy := route.AdaptiveScore(10, 8, 10, nil, 0)
	if !(busy < base) {
		t.Fatalf("util demotion: base=%v busy=%v", base, busy)
	}
}

func TestWeightedOrderWithoutReplacementStable(t *testing.T) {
	weights := []float64{1, 50, 10}
	rolls := []float64{0.01, 0.5, 0.9}
	a := route.WeightedOrderWithoutReplacement(weights, rolls)
	b := route.WeightedOrderWithoutReplacement(weights, rolls)
	if len(a) != 3 || a[0] != b[0] || a[1] != b[1] || a[2] != b[2] {
		t.Fatalf("a=%v b=%v", a, b)
	}
}

func TestAdaptivePickWeightedSameRollStable(t *testing.T) {
	items := []route.Candidate{
		{ID: "a", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 1},
		{ID: "b", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 50},
		{ID: "c", Provider: "qoder", Ready: true, DownUntilOK: true, HasModel: true, Priority: 10},
	}
	first := route.AdaptivePickWeighted(items, "", 0.1)
	second := route.AdaptivePickWeighted(items, "", 0.1)
	if first.ID != second.ID {
		t.Fatalf("same roll diverged: %q vs %q", first.ID, second.ID)
	}
}

func TestAdaptiveScoreLatencyVsPeer(t *testing.T) {
	ok := route.AdaptiveScore(10, 0, 0, &route.AdaptiveSample{LatencyEMA: 100, Samples: 3, Fresh: true}, 100)
	slow := route.AdaptiveScore(10, 0, 0, &route.AdaptiveSample{LatencyEMA: 500, Samples: 3, Fresh: true}, 100)
	if !(slow < ok) {
		t.Fatalf("latency demotion: ok=%v slow=%v", ok, slow)
	}
	noPeer := route.AdaptiveScore(10, 0, 0, &route.AdaptiveSample{LatencyEMA: 500, Samples: 3, Fresh: true}, 0)
	base := route.AdaptiveScore(10, 0, 0, nil, 0)
	if noPeer != base {
		t.Fatalf("peerMedian 0 must skip latency demotion: noPeer=%v base=%v", noPeer, base)
	}
}

func TestAdaptiveScoreIgnoresColdLatencySample(t *testing.T) {
	base := route.AdaptiveScore(10, 0, 0, nil, 100)
	cold := route.AdaptiveScore(10, 0, 0, &route.AdaptiveSample{LatencyEMA: 5000, Samples: 1, Fresh: true}, 100)
	if cold != base {
		t.Fatalf("single TTFB sample must not demote: cold=%v base=%v", cold, base)
	}
	warm := route.AdaptiveScore(10, 0, 0, &route.AdaptiveSample{LatencyEMA: 5000, Samples: route.AdaptiveLatencyMinSamples, Fresh: true}, 100)
	if !(warm < base) {
		t.Fatalf("warm slow sample should demote: warm=%v base=%v", warm, base)
	}
}

func TestAdaptiveScoreWithQuotaBoostIsAdditive(t *testing.T) {
	base := route.AdaptiveScore(5, 0, 0, nil, 0)
	boosted := route.AdaptiveScoreWithQuota(5, 0, 0, nil, 0, 20)
	if !(boosted > base) {
		t.Fatalf("quota boost must increase adaptive weight: base=%v boosted=%v", base, boosted)
	}
	if got := route.AdaptiveScoreWithQuota(5, 0, 0, nil, 0, 0); got != base {
		t.Fatalf("zero quota boost must preserve score: got=%v base=%v", got, base)
	}
}
