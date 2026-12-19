package executor

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/route"
)

// flatStrictPlan builds a flat (no compiled seats) aggregate plan whose
// members carry compile-time canvas seat groups, mirroring a document made of
// plain member seats (the common console canvas).
func flatStrictPlan(allowFallbacks bool) *AggregatePlan {
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "outer", Strategy: accounts.AggregationPriority, AllowFallbacks: allowFallbacks,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "model-b", Priority: 0, Weight: 100, SeatGroup: 1},
			{Provider: "qoder", Region: "global", Model: "model-a", Priority: 1, Weight: 100, SeatGroup: 2},
		},
	})
	plan.EnableStrictSeatLock()
	return plan
}

func TestFlatRouteFailoverDisabledLocksFirstSeatGroup(t *testing.T) {
	// Only the second seat group has a ready account. With failover off the
	// flat route must stay on group 1 and fail instead of escaping to qoder.
	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	exec := ChatExecutor{Pool: pool}

	item, err := exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, flatStrictPlan(false))
	if err == nil {
		t.Fatalf("failover off must fail when first seat group has no account, got %+v", item)
	}
	if item.ID != "" {
		t.Fatalf("failover off must not escape to a later seat group, got %q", item.ID)
	}

	// Failover on keeps the ordered fallback and reaches the ready group.
	item, err = exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, flatStrictPlan(true))
	if err != nil {
		t.Fatalf("failover on should reach the ready later group: %v", err)
	}
	if item.ID != "q1" {
		t.Fatalf("failover on should pick q1, got %q", item.ID)
	}
}

func TestFlatRouteFailoverDisabledSchedulesWithinFirstGroup(t *testing.T) {
	// The first seat group is a wildcard member over two workbuddy accounts;
	// the second group has a qoder account. Strict lock must pick inside the
	// first group and never cross to qoder.
	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "wb2", Provider: "workbuddy", Region: "cn", Models: []string{"model-b"}})
	pool.Upsert(Item{ID: "wb1", Provider: "workbuddy", Region: "cn", Models: []string{"model-b"}})
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	exec := ChatExecutor{Pool: pool}

	item, err := exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, flatStrictPlan(false))
	if err != nil {
		t.Fatalf("first seat group has ready accounts: %v", err)
	}
	if item.ID != "wb1" && item.ID != "wb2" {
		t.Fatalf("strict lock must stay inside first seat group, got %q", item.ID)
	}
}

func TestFlatRouteLegacyMembersWithoutGroupsAreNotLocked(t *testing.T) {
	// Legacy member lists (no document) carry SeatGroup=0. Disabling failover
	// must preserve historical behavior: no group lock, normal pool pick.
	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	plan := NewAggregatePlan(accounts.Aggregation{
		ID: "outer", Strategy: accounts.AggregationPriority, AllowFallbacks: false,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Model: "model-b", Priority: 0, Weight: 100},
			{Provider: "qoder", Model: "model-a", Priority: 1, Weight: 100},
		},
	})
	plan.EnableStrictSeatLock()
	if plan.lockSeatGroup != 0 {
		t.Fatalf("legacy ungrouped members must not lock, got %d", plan.lockSeatGroup)
	}
	exec := ChatExecutor{Pool: pool}
	item, err := exec.pick("req", "", "", "", "outer", nil, map[string]struct{}{}, nil, plan)
	if err != nil {
		t.Fatalf("legacy route should still pick the ready qoder account: %v", err)
	}
	if item.ID != "q1" {
		t.Fatalf("legacy route picked %q, want q1", item.ID)
	}
}

// TestCompiledDocumentFailoverDisabledDoesNotEscapeToLastSeat mirrors the
// reported console canvas: four ordered provider seats, the first three have
// no ready account and only the last "custom API" seat does. With failover
// disabled the request must fail on the first seat instead of landing on the
// last one.
func TestCompiledDocumentFailoverDisabledDoesNotEscapeToLastSeat(t *testing.T) {
	doc := `{"version":1,"steps":[
	  {"id":"b1","kind":"member","provider":"workbuddy","region":"cn","model":"model-b","account_ids":["wb1","wb2","wb3"]},
	  {"id":"b2","kind":"member","provider":"trae","model":"model-t"},
	  {"id":"b3","kind":"member","provider":"codearts","model":"model-c"},
	  {"id":"b4","kind":"member","provider":"custom","model":"model-x","account_ids":["c1","c2"]}
	]}`
	agg := accounts.Aggregation{
		ID: "deepseek", Strategy: accounts.AggregationPriority, AllowFallbacks: false, Document: doc,
	}
	compiled, seats, _, err := route.CompilePipeline(agg, nil, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(seats) != 0 {
		t.Fatalf("plain member canvas must stay flat (seats=nil), got %d", len(seats))
	}
	plan := NewAggregatePlan(compiled)
	plan.Seats = seats
	plan.EnableStrictSeatLock()
	if plan.lockSeatGroup == 0 {
		t.Fatal("expected the first canvas seat group to be locked")
	}

	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "c1", Provider: "custom", Region: "global", Models: []string{"model-x"}})
	pool.Upsert(Item{ID: "c2", Provider: "custom", Region: "global", Models: []string{"model-x"}})
	exec := ChatExecutor{Pool: pool}

	item, err := exec.pick("req", "", "", "", "deepseek", nil, map[string]struct{}{}, nil, plan)
	if err == nil {
		t.Fatalf("strict lock must fail when the first seat has no account, got %+v", item)
	}
	if item.ID != "" {
		t.Fatalf("strict lock escaped to the last custom seat: %q", item.ID)
	}
}

// TestCompiledDocumentFailoverEnabledStillWalksToLastSeat is the control: with
// failover enabled the same canvas walks ordered seats and reaches the ready
// last seat, preserving standard ordered-failover behavior.
func TestCompiledDocumentFailoverEnabledStillWalksToLastSeat(t *testing.T) {
	doc := `{"version":1,"steps":[
	  {"id":"b1","kind":"member","provider":"workbuddy","region":"cn","model":"model-b"},
	  {"id":"b4","kind":"member","provider":"custom","model":"model-x"}
	]}`
	agg := accounts.Aggregation{
		ID: "deepseek", Strategy: accounts.AggregationPriority, AllowFallbacks: true, Document: doc,
	}
	compiled, seats, _, err := route.CompilePipeline(agg, nil, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	plan := NewAggregatePlan(compiled)
	plan.Seats = seats
	plan.EnableStrictSeatLock()
	if plan.lockSeatGroup != 0 {
		t.Fatalf("failover enabled must not lock, got group %d", plan.lockSeatGroup)
	}

	pool := NewPool(nil, nil)
	pool.SetAggregationStrategyOverride(true)
	pool.Upsert(Item{ID: "c1", Provider: "custom", Region: "global", Models: []string{"model-x"}})
	exec := ChatExecutor{Pool: pool}
	item, err := exec.pick("req", "", "", "", "deepseek", nil, map[string]struct{}{}, nil, plan)
	if err != nil {
		t.Fatalf("ordered failover should reach the ready last seat: %v", err)
	}
	if item.ID != "c1" {
		t.Fatalf("ordered failover picked %q, want c1", item.ID)
	}
}

func TestExplainSeatsFlatStrictMarksLaterGroupsLocked(t *testing.T) {
	// Even when a later seat group has a ready account, the preview must mark
	// it locked under failover-off so the console cannot imply it is reachable.
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	plan := flatStrictPlan(false) // group 1 workbuddy (no account), group 2 qoder (ready)
	if !plan.StrictFirstSeatLocked() {
		t.Fatal("expected strict first-seat lock")
	}
	attempts := ExplainSeats(pool, plan)
	if len(attempts) != 2 {
		t.Fatalf("want 2 seat attempts, got %d: %+v", len(attempts), attempts)
	}
	if attempts[0].Status != "skipped" || attempts[0].Reason != "no ready account" {
		t.Fatalf("first seat with no account should report no ready account, got %+v", attempts[0])
	}
	if attempts[1].Status != "skipped" || attempts[1].Reason != "locked_first_seat" {
		t.Fatalf("later seat must be marked locked even when ready, got %+v", attempts[1])
	}
}

func TestExplainSeatsFailoverOnDoesNotLock(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Models: []string{"model-a"}})
	plan := flatStrictPlan(true)
	if plan.StrictFirstSeatLocked() {
		t.Fatal("failover enabled must not lock")
	}
	attempts := ExplainSeats(pool, plan)
	if len(attempts) != 2 {
		t.Fatalf("want 2 attempts, got %d", len(attempts))
	}
	if attempts[1].Status != "waiting" || attempts[1].Reason != "" {
		t.Fatalf("ready later seat should stay reachable in preview, got %+v", attempts[1])
	}
}

func TestExplainSeatsNestedSeatsTruncatesWhenFailoverOff(t *testing.T) {
	// Nested-seat plans (compiled groups) truncate at the first top-level seat
	// in pickSeats; the preview must mirror that and lock later top-level seats.
	plan := NewAggregatePlan(accounts.Aggregation{ID: "g", AllowFallbacks: false})
	plan.Seats = []accounts.RouteSeat{
		{Kind: "member", Member: accounts.AggregationMember{Provider: "workbuddy", Model: "m1"}},
		{Kind: "member", Member: accounts.AggregationMember{Provider: "custom", Model: "m2"}},
	}
	attempts := ExplainSeats(nil, plan)
	if len(attempts) != 2 {
		t.Fatalf("want 2 attempts, got %d", len(attempts))
	}
	if attempts[0].Status != "waiting" {
		t.Fatalf("first seat should be inspected, got %+v", attempts[0])
	}
	if attempts[1].Status != "skipped" || attempts[1].Reason != "locked_first_seat" {
		t.Fatalf("second top-level seat must be locked, got %+v", attempts[1])
	}
}
