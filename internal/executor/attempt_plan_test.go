package executor

import (
	"context"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestDecideAttemptCommittedStreamNeverFailsOver(t *testing.T) {
	plan := AttemptPlan{AllowFallbacks: true, HasPeer: true, KindBudgetLeft: 3}
	plan.StreamHeadersCommitted = true
	outcome := AttemptOutcome{
		Stage: AttemptStageStream, AccountID: "a", Provider: "p", Model: "real",
		Member: "member", ErrorKind: "unavailable", ErrorCode: "stream_idle_timeout",
		FailoverAllowed: true, Cooldown: 0, ClientResponseCommitted: true,
	}
	got := DecideAttempt(plan, outcome)
	if got.Action != ActionTerminal || got.Failover || got.Reason != "response_committed" {
		t.Fatalf("committed stream decision = %+v", got)
	}
	if got.AccountID != "a" || got.Provider != "p" || got.Model != "real" || got.Member != "member" {
		t.Fatalf("decision identity lost: %+v", got)
	}
}

func TestDecideAttemptDisablesFallbackAndTerminalErrors(t *testing.T) {
	plan := AttemptPlan{AllowFallbacks: false, HasPeer: true, KindBudgetLeft: 3}
	if got := DecideAttempt(plan, AttemptOutcome{Stage: AttemptStageDispatch, ErrorKind: "rate_limit", FailoverAllowed: true}); got.Action != ActionTerminal {
		t.Fatalf("strict fallback must terminate: %+v", got)
	}
	plan.AllowFallbacks = true
	for _, outcome := range []AttemptOutcome{
		{Stage: AttemptStageDispatch, ErrorKind: KindCanceled, FailoverAllowed: true},
		{Stage: AttemptStageDispatch, ErrorKind: KindInvalidRequest, FailoverAllowed: true},
		{Stage: AttemptStageDispatch, ErrorKind: "unavailable", ErrorCode: "tls_verify_failed", FailoverAllowed: true},
		{Stage: AttemptStageTerminal, ErrorKind: "unavailable", FailoverAllowed: true},
	} {
		if got := DecideAttempt(plan, outcome); got.Action != ActionTerminal || got.Failover {
			t.Fatalf("terminal outcome %+v -> %+v", outcome, got)
		}
	}
}

func TestDecideAttemptAllowsRetryAndRecordsCooldown(t *testing.T) {
	plan := AttemptPlan{AllowFallbacks: true, HasPeer: true, KindBudgetLeft: 2}
	outcome := AttemptOutcome{
		Stage: AttemptStageDispatch, AccountID: "a", Provider: "p", Model: "m",
		ErrorKind: "rate_limit", ErrorCode: "rate_limit", FailoverAllowed: true, Cooldown: 30 * 1e9,
	}
	got := DecideAttempt(plan, outcome)
	if got.Action != ActionRetry || !got.Failover || !got.Cool || got.Scope != CoolScopeModel || got.CooldownUntil.IsZero() {
		t.Fatalf("retry decision = %+v", got)
	}
}

func TestAttemptPlanWithAttemptStateDoesNotMutateFrozenPlan(t *testing.T) {
	plan := AttemptPlan{
		RequestID: "req-1",
		Candidates: []AttemptCandidate{
			{AccountID: "acct-a", Provider: "qoder", Region: "global", Model: "real-a", Member: "member-a"},
			{AccountID: "acct-b", Provider: "trae", Region: "cn", Model: "real-b", Member: "member-b"},
		},
		AllowFallbacks: true, MemberBudget: 2, AccountBudget: 200,
		SessionKey: "session-1", PinFirstSeat: true, CooldownScope: CoolScopeAccount,
	}
	originalHasPeer := plan.HasPeer
	originalKindLeft := plan.KindBudgetLeft
	originalCommitted := plan.StreamHeadersCommitted
	derived := plan.WithAttemptState(AttemptState{
		HasPeer: true, KindBudgetLeft: 7, StreamHeadersCommitted: true, CooldownScope: CoolScopeModel,
	})
	if plan.HasPeer != originalHasPeer || plan.KindBudgetLeft != originalKindLeft ||
		plan.StreamHeadersCommitted != originalCommitted || plan.CooldownScope != CoolScopeAccount {
		t.Fatalf("WithAttemptState mutated frozen plan: %+v", plan)
	}
	if !derived.HasPeer || derived.KindBudgetLeft != 7 || !derived.StreamHeadersCommitted || derived.CooldownScope != CoolScopeModel {
		t.Fatalf("derived attempt state not applied: %+v", derived)
	}
	if derived.RequestID != plan.RequestID || derived.SessionKey != "session-1" || !derived.PinFirstSeat || len(derived.Candidates) != 2 {
		t.Fatalf("with attempt state lost frozen policy: %+v", derived)
	}
}

func TestAttemptPlanCandidateForReturnsConcreteMember(t *testing.T) {
	plan := AttemptPlan{Candidates: []AttemptCandidate{{
		AccountID: "acct-a", Provider: "qoder", Region: "cn", Model: "real-model", Member: "member-a",
	}}}
	candidate, ok := plan.CandidateFor("acct-a")
	if !ok || candidate.Provider != "qoder" || candidate.Model != "real-model" || candidate.Member != "member-a" {
		t.Fatalf("candidate = %+v, %v", candidate, ok)
	}
	candidate.Provider = "mutated"
	if again, _ := plan.CandidateFor("acct-a"); again.Provider != "qoder" {
		t.Fatalf("CandidateFor leaked a mutable snapshot: %+v", again)
	}
	if _, ok := plan.CandidateFor("missing"); ok {
		t.Fatal("missing candidate unexpectedly resolved")
	}
}

func TestDecideAttemptUsesFrozenFailureIdentityAndCooldownScope(t *testing.T) {
	plan := AttemptPlan{AllowFallbacks: true, HasPeer: true, KindBudgetLeft: 2}
	outcome := AttemptOutcome{
		Stage: AttemptStageStream, AccountID: "acct-a", Provider: "qoder",
		Model: "real-member", Member: "member-a", ErrorKind: KindRateLimit,
		FailoverAllowed: true, Cooldown: 45 * 1e9,
	}
	got := DecideAttempt(plan, outcome)
	if got.AccountID != "acct-a" || got.Provider != "qoder" || got.Model != "real-member" || got.Member != "member-a" {
		t.Fatalf("decision identity = %+v", got)
	}
	if got.Scope != CoolScopeModel || !got.Cool || got.Duration != 45*1e9 || got.Action != ActionRetry {
		t.Fatalf("decision = %+v", got)
	}
	if plan.HasPeer != true || plan.KindBudgetLeft != 2 {
		t.Fatalf("DecideAttempt mutated plan: %+v", plan)
	}
}

func TestRouteLoopFrozenPlanCarriesConcreteAggregateMemberIdentity(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"real-a", "real-b"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "logical", Strategy: accounts.AggregationPriority, AllowFallbacks: true, MaxAttempts: 2,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Region: "cn", Model: "real-a", AccountID: "q1", Priority: 0},
			{Provider: "qoder", Region: "cn", Model: "real-b", AccountID: "q1", Priority: 1},
		},
	})
	e := ChatExecutor{Pool: pool, Providers: providers.NewRegistry()}
	ctx := WithAggregatePlan(context.Background(), plan)
	loop := e.newRouteLoop(ctx, "", "", translate.ChatRequest{Model: "logical"})
	if len(loop.attemptPlan.Candidates) != 2 {
		t.Fatalf("frozen candidates = %+v, want both concrete (account, member) pairs", loop.attemptPlan.Candidates)
	}
	seen := map[string]AttemptCandidate{}
	for _, candidate := range loop.attemptPlan.Candidates {
		seen[candidate.Model] = candidate
	}
	a, okA := seen["real-a"]
	b, okB := seen["real-b"]
	if !okA || !okB || a.AccountID != "q1" || b.AccountID != "q1" || a.Member == "" || b.Member == "" || a.Member == b.Member {
		t.Fatalf("frozen concrete members = %+v", loop.attemptPlan.Candidates)
	}
	if !loop.attemptPlan.AllowFallbacks {
		t.Fatalf("frozen plan lost aggregate AllowFallbacks: %+v", loop.attemptPlan)
	}
}

func TestRouteLoopFrozenPlanHonorsAggregateDisabledFallbacks(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"real-a"}})
	pool.Upsert(Item{ID: "q2", Provider: "qoder", Region: "cn", Runtime: string(providers.RuntimeInProcess), Models: []string{"real-b"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "logical", Strategy: accounts.AggregationPriority, AllowFallbacks: false, MaxAttempts: 2,
		Members: []accounts.AggregationMember{
			{Provider: "qoder", Region: "cn", Model: "real-a", AccountID: "q1", Priority: 0},
			{Provider: "qoder", Region: "cn", Model: "real-b", AccountID: "q2", Priority: 1},
		},
	})
	e := ChatExecutor{Pool: pool, Providers: providers.NewRegistry()}
	loop := e.newRouteLoop(WithAggregatePlan(context.Background(), plan), "", "", translate.ChatRequest{Model: "logical"})
	if loop.attemptPlan.AllowFallbacks {
		t.Fatalf("frozen plan invented fallbacks for strict aggregate: %+v", loop.attemptPlan)
	}
	if len(loop.attemptPlan.Candidates) > 1 {
		t.Fatalf("strict aggregate froze %d candidates, want at most 1: %+v", len(loop.attemptPlan.Candidates), loop.attemptPlan.Candidates)
	}
}
