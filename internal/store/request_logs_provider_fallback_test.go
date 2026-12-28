package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// Provider/realm resolution for request logs has three fallbacks that are easy
// to break and were previously untested: the logged provider wins, an empty
// logged provider inherits the account's, and a missing account is '(unknown)'
// for grouping but '' for the single-row detail view.

func seedFallbackAccount(t *testing.T, s *Store, id, provider, region string) {
	t.Helper()
	if _, err := s.DB().Exec(
		`INSERT INTO accounts (id, name, provider, provider_region, created_at, updated_at) VALUES (?, ?, ?, ?, '', '')`,
		id, id, provider, region); err != nil {
		t.Fatal(err)
	}
}

func seedFallbackLog(t *testing.T, s *Store, id, accountID, provider string, at time.Time) {
	t.Helper()
	prompt, completion := 10, 5
	if err := s.InsertRequestLog(context.Background(), accounts.RequestLog{
		ID: id, CreatedAt: at, FinishedAt: &at, Status: accounts.RequestStatusOK,
		RequestedModel: "glm-5.3", MappedModel: "glm-5.3",
		AccountID: accountID, APIKeyID: "key_a", Provider: provider, Routing: "pool",
		PromptTokens: &prompt, CompletionTokens: &completion,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRequestLogProviderFilterUsesAccountFallback(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	seedFallbackAccount(t, s, "acc_cn", "qoder", "cn")
	seedFallbackAccount(t, s, "acc_wb", "workbuddy", "global")
	at := time.Now().UTC().Add(-time.Hour)
	seedFallbackLog(t, s, "q1", "acc_cn", "", at)
	seedFallbackLog(t, s, "q2", "acc_cn", "qoder", at)
	seedFallbackLog(t, s, "w1", "acc_wb", "", at)
	seedFallbackLog(t, s, "x1", "acc_gone", "", at)
	seedFallbackLog(t, s, "t1", "acc_cn", "trae", at)

	ctx := context.Background()
	list, err := s.ListRequestLogs(ctx, accounts.RequestLogFilter{Provider: "qoder", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if list.Total != 2 || len(list.Items) != 2 {
		t.Fatalf("provider filter: total=%d items=%d, want 2/2", list.Total, len(list.Items))
	}
	for _, item := range list.Items {
		if item.ID != "q1" && item.ID != "q2" {
			t.Fatalf("unexpected row %q in qoder filter", item.ID)
		}
	}

	unknown, err := s.ListRequestLogs(ctx, accounts.RequestLogFilter{Provider: "(unknown)", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Total != 1 || len(unknown.Items) != 1 || unknown.Items[0].ID != "x1" {
		t.Fatalf("(unknown) filter: total=%d items=%d", unknown.Total, len(unknown.Items))
	}

	// The single-row view keeps the empty-string fallback, not '(unknown)'.
	orphan, err := s.GetRequestLog(ctx, "x1")
	if err != nil {
		t.Fatal(err)
	}
	if orphan.Provider != "" {
		t.Fatalf("GetRequestLog orphan provider=%q, want empty", orphan.Provider)
	}
	inherited, err := s.GetRequestLog(ctx, "q1")
	if err != nil {
		t.Fatal(err)
	}
	if inherited.Provider != "qoder" {
		t.Fatalf("GetRequestLog inherited provider=%q, want qoder", inherited.Provider)
	}
	logged, err := s.GetRequestLog(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if logged.Provider != "trae" {
		t.Fatalf("GetRequestLog logged provider=%q, want trae (logged must win)", logged.Provider)
	}
}

func TestUsageRealmBucketsResolveAccountRegion(t *testing.T) {
	s, err := OpenStore(filepath.Join(t.TempDir(), "qoder.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	seedFallbackAccount(t, s, "acc_cn", "qoder", "cn")
	seedFallbackAccount(t, s, "acc_global", "workbuddy", "global")
	now := time.Now().UTC()
	at := now.Add(-30 * time.Minute)
	seedFallbackLog(t, s, "c1", "acc_cn", "", at)
	seedFallbackLog(t, s, "c2", "acc_cn", "", at)
	seedFallbackLog(t, s, "g1", "acc_global", "", at)
	seedFallbackLog(t, s, "u1", "acc_gone", "", at)

	ctx := context.Background()
	usage, err := s.SummarizeRequestUsage(ctx, now.Add(-time.Hour), now.Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, row := range usage.ByRealm {
		got[row.Key] = row.Requests
	}
	want := map[string]int{"cn": 2, "global": 1, "(unknown)": 1}
	if len(got) != len(want) {
		t.Fatalf("realm buckets=%v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("realm %q: got %d requests, want %d (all=%v)", k, got[k], v, got)
		}
	}
	if usage.Totals.Requests != 4 {
		t.Fatalf("totals requests=%d, want 4", usage.Totals.Requests)
	}

	stats, err := s.SummarizeRequestLogs(ctx, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]int{}
	for _, p := range stats.Providers {
		providers[p.Key] = p.Count
	}
	if providers["qoder"] != 2 || providers["workbuddy"] != 1 || providers["(unknown)"] != 1 {
		t.Fatalf("provider ranking=%v, want qoder=2 workbuddy=1 (unknown)=1", providers)
	}
}
