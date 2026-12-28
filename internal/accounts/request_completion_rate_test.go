package accounts

import (
	"math"
	"testing"
)

func TestRequestCompletionRateExcludesCancelsFromDenominator(t *testing.T) {
	cases := []struct {
		name                   string
		ok, canceled, requests int
		want                   float64
	}{
		{name: "empty window", ok: 0, canceled: 0, requests: 0, want: 0},
		{name: "only cancels", ok: 0, canceled: 3, requests: 3, want: 0},
		{name: "all completed", ok: 4, canceled: 0, requests: 4, want: 1},
		{name: "mixed window", ok: 1, canceled: 1, requests: 4, want: 1.0 / 3.0},
		{name: "cancels do not dilute", ok: 2, canceled: 2, requests: 4, want: 1},
		{name: "incomplete and error count against", ok: 0, canceled: 0, requests: 2, want: 0},
		{name: "never exceeds one", ok: 5, canceled: 0, requests: 3, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RequestCompletionRate(tc.ok, tc.canceled, tc.requests)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("RequestCompletionRate(ok=%d canceled=%d requests=%d) = %v, want %v",
					tc.ok, tc.canceled, tc.requests, got, tc.want)
			}
		})
	}
}
