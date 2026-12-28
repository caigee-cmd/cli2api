package store

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// More than 20 distinct models and accounts: the credit leaders must not be
// selected from the already truncated token leaders. Include ties, missing
// latency, observed zero and unobserved usage in the same data set.
func TestUsageIndependentRanksAndKeyFilter(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 25 {
		account := fmt.Sprintf("a%02d", i)
		seedFallbackAccount(t, s, account, "qoder", "global")
		for j := 0; j <= i%3; j++ {
			prompt, hits, latency, credit := 100-i, 5, i+j, float64(i)/4
			log := accounts.RequestLog{
				ID: fmt.Sprintf("r%d-%d", i, j), CreatedAt: base.Add(time.Duration(i) * time.Second),
				Status: accounts.RequestStatusOK, RequestedModel: fmt.Sprintf("m%02d", i),
				AccountID: account, APIKeyID: "a", PromptTokens: &prompt, CacheReadTokens: &hits,
			}
			if j == 0 {
				log.Credits, log.LatencyMs = &credit, &latency
			}
			if err := s.InsertRequestLog(t.Context(), log); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.InsertRequestLog(t.Context(), accounts.RequestLog{ID: "other", CreatedAt: base, Status: accounts.RequestStatusError, APIKeyID: "b"}); err != nil {
		t.Fatal(err)
	}
	to := base.Add(time.Hour)
	for _, key := range []string{"a", "b", "", "empty"} {
		got, err := s.SummarizeRequestUsage(t.Context(), base, to, key)
		if err != nil {
			t.Fatal(err)
		}
		switch key {
		case "a":
			if got.Totals.Requests != 49 || got.Totals.CreditSamples != 25 || got.Totals.Credits != 75 || got.Totals.CreditTokens != 2200 || got.Totals.AvgLatencyMs == nil || *got.Totals.AvgLatencyMs != 12 {
				t.Fatalf("totals: %+v", got.Totals)
			}
			if len(got.ByModel) != 20 || len(got.CreditByModel) != 20 || len(got.ByAccount) != 20 || len(got.CreditByAccount) != 20 {
				t.Fatal("all four rankings must be limited separately")
			}
			if got.ByModel[0].Key != "m02" || got.ByAccount[0].Key != "a02" || got.CreditByModel[0].Key != "m24" || got.CreditByAccount[0].Key != "a24" {
				t.Fatal("token and credit rankings are not independent")
			}
			if len(got.ByRealm) != 1 || got.ByRealm[0].Requests != 49 || got.ByRealm[0].AvgLatencyMs == nil || *got.ByRealm[0].AvgLatencyMs != 12 {
				t.Fatalf("realm rollup = %+v", got.ByRealm)
			}
		case "b":
			if got.Totals.Errors != 1 || got.Totals.AvgLatencyMs != nil || got.Totals.CreditsPer1MTokens != nil || got.ByAccount[0].Key != "(unassigned)" || got.ByRealm[0].Key != "(unknown)" || got.ByModel[0].Key != "(unknown)" {
				t.Fatalf("missing values: %+v", got)
			}
		case "":
			if got.Totals.Requests != 50 || got.Totals.OK != 49 || got.Totals.Errors != 1 {
				t.Fatalf("unfiltered totals: %+v", got.Totals)
			}
		case "empty":
			if got.Totals.Requests != 0 || got.Series == nil || got.ByModel == nil || got.CreditByAccount == nil {
				t.Fatalf("empty window: %+v", got)
			}
		}
	}
}
