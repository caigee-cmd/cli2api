package executor

import (
	"maps"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func TestCompileAggregatePreviewClassifiesOnlyReachedBranches(t *testing.T) {
	const outerDoc = `{"version":1,"steps":[
	  {"id":"root","kind":"branch","classifier":{"provider":"qoder","model":"root-classifier"},"paths":[
	    {"id":"chosen","label":"Chosen","steps":[
	      {"id":"nested","kind":"group","aggregation_id":"inner"}
	    ]},
	    {"id":"unused","label":"Unused","steps":[
	      {"id":"unused-branch","kind":"branch","classifier":{"provider":"workbuddy","model":"unused-classifier"},"fallback":[
	        {"id":"unused-member","kind":"member","provider":"workbuddy","model":"unused-model"}
	      ]}
	    ]}
	  ]}
	]}`
	const innerDoc = `{"version":1,"steps":[
	  {"id":"inner-branch","kind":"branch","classifier":{"provider":"qoder","model":"inner-classifier"},"paths":[
	    {"id":"match","label":"Match","intent":"match","steps":[
	      {"id":"selected-member","kind":"member","provider":"qoder","model":"selected-model"}
	    ]}
	  ],"fallback":[{"id":"inner-fallback","kind":"member","provider":"qoder","model":"fallback-model"}]}
	]}`
	catalog := map[string]accounts.Aggregation{
		"inner": {ID: "inner", Enabled: true, Document: innerDoc},
	}
	var visits []string
	plan, path, err := CompileAggregatePreview(
		accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationPriority, Document: outerDoc},
		catalog, "request", func(target accounts.ClassifierTarget) string {
			visits = append(visits, target.Key())
			if target.Model == "root-classifier" {
				return "Chosen"
			}
			if target.Model == "inner-classifier" {
				return "Match"
			}
			return ""
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if path != "Chosen" {
		t.Fatalf("path = %q, want Chosen", path)
	}
	if len(visits) != 2 || visits[0] != "qoder||root-classifier" || visits[1] != "qoder||inner-classifier" {
		t.Fatalf("classifier visits = %v, want only reached root and nested branches", visits)
	}
	if plan == nil || len(plan.Members) != 1 || plan.Members[0].Model != "selected-model" || len(plan.Seats) != 1 || plan.Seats[0].Kind != "group" {
		t.Fatalf("compiled plan = %+v, want selected nested member path", plan)
	}
}

func TestPreviewAggregateUsesCurrentNestedFEFOCandidateWithoutMutation(t *testing.T) {
	pool := NewPool(nil, nil)
	now := time.Now()
	for id, expiry := range map[string]time.Duration{"late": 72 * time.Hour, "early": 24 * time.Hour} {
		pool.Upsert(Item{
			ID: id, Provider: "qoder", Models: []string{id},
			Quota: &accounts.QuotaSnapshot{Packages: []accounts.QuotaPackage{{
				Scope: accounts.QuotaPackageScopeAccountFEFO, Unit: "credits", Remain: 1, EndsAt: now.Add(expiry).Unix(),
			}}},
		})
	}
	pool.Upsert(Item{ID: "outer-fallback", Provider: "workbuddy", Models: []string{"outer-fallback"}})
	pool.lastPicked = make(map[string]string)
	pool.lastPicked["sentinel"] = "unchanged"
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationPriority})
	plan.Seats = []accounts.RouteSeat{
		{
			ID: "nested-fefo", Kind: "group", Priority: 0, GroupStrategy: accounts.AggregationFEFOStrategy,
			GroupMembers: []accounts.AggregationMember{
				{Provider: "qoder", Model: "early", Priority: 0},
				{Provider: "qoder", Model: "late", Priority: 1},
			},
		},
		{ID: "fallback", Kind: "member", Priority: 1, Member: accounts.AggregationMember{Provider: "workbuddy", Model: "outer-fallback"}},
	}
	q := RouteQuery{PublicModel: plan.ID}
	beforePicked := maps.Clone(pool.lastPicked)
	beforeEarly, _ := pool.ByID("early")
	beforeLate, _ := pool.ByID("late")
	expected := pool.selectAggregate(plan, q, false)
	candidate, ok := pool.PreviewAggregate(plan, q)
	if !ok || candidate.Status != "candidate" || candidate.ID != "qoder/early" || candidate.Model != expected.Member.Model || !expected.Available {
		t.Fatalf("candidate=%+v ok=%v expected=%+v", candidate, ok, expected)
	}
	if expected.Member.Model != "early" {
		t.Fatalf("FEFO candidate = %+v, want early", expected)
	}
	afterEarly, _ := pool.ByID("early")
	afterLate, _ := pool.ByID("late")
	if beforeEarly.InFlight != afterEarly.InFlight || beforeLate.InFlight != afterLate.InFlight || !maps.Equal(beforePicked, pool.lastPicked) {
		t.Fatalf("preview mutated slots/cursors: early %d→%d late %d→%d picked=%v", beforeEarly.InFlight, afterEarly.InFlight, beforeLate.InFlight, afterLate.InFlight, pool.lastPicked)
	}
}

func TestPreviewAggregateReturnsCoolingHintWithoutReservation(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "cooling", Provider: "qoder", Models: []string{"model"}})
	pool.MarkClassified("cooling", Classified{Kind: KindRateLimit, Model: "model", Cooldown: time.Minute})
	plan := NewAggregatePlan(accounts.Aggregation{ID: "outer", Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{{Provider: "qoder", Model: "model"}}})
	before, _ := pool.ByID("cooling")
	candidate, ok := pool.PreviewAggregate(plan, RouteQuery{PublicModel: plan.ID})
	after, _ := pool.ByID("cooling")
	if !ok || candidate.Status != "skipped" || candidate.Reason != "no ready account" || candidate.Model != "model" {
		t.Fatalf("cooling hint = %+v ok=%v", candidate, ok)
	}
	if before.InFlight != after.InFlight {
		t.Fatalf("cooling preview changed in-flight count: %d → %d", before.InFlight, after.InFlight)
	}
}
