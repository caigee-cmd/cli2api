package route_test

import (
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/route"
)

func TestPipelineKeywordSelectsPathAndKeepsOrder(t *testing.T) {
	doc := `{
	  "version": 1,
	  "steps": [
	    {"id":"b","kind":"branch","paths":[
	      {"id":"plan","label":"Plan","keywords":["plan"],"steps":[
	        {"id":"z","kind":"member","provider":"qoder","model":"model-z","account_id":"acc-z","weight":10},
	        {"id":"a","kind":"member","provider":"workbuddy","model":"model-a","weight":20}
	      ]},
	      {"id":"def","label":"Default","fallback":true,"steps":[
	        {"id":"d","kind":"member","provider":"trae","model":"model-d"}
	      ]}
	    ]}
	  ]
	}`
	agg, seats, path, err := route.CompilePipeline(accounts.Aggregation{ID: "mine", Document: doc, Strategy: accounts.AggregationPriority}, nil, "please plan this", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != "Plan" {
		t.Fatalf("path = %s", path)
	}
	if seats != nil {
		t.Fatalf("flat path should not become seats: %+v", seats)
	}
	if len(agg.Members) != 2 || agg.Members[0].Model != "model-z" || agg.Members[1].Model != "model-a" {
		t.Fatalf("members = %+v", agg.Members)
	}
	if agg.Members[1].Weight != 20 {
		t.Fatalf("weight = %d", agg.Members[1].Weight)
	}
	if agg.Members[0].AccountID != "acc-z" {
		t.Fatalf("account = %q", agg.Members[0].AccountID)
	}
}

func TestPipelineFallbackWhenClassifierMisses(t *testing.T) {
	doc := `{
	  "version": 1,
	  "steps": [
	    {"id":"b","kind":"branch","classifier":{"provider":"qoder","model":"small"},"paths":[
	      {"id":"plan","label":"Plan","intent":"plan","steps":[
	        {"id":"p","kind":"member","provider":"qoder","model":"planner"}
	      ]},
	      {"id":"def","label":"Default","fallback":true,"steps":[
	        {"id":"d","kind":"member","provider":"trae","model":"general"}
	      ]}
	    ]}
	  ]
	}`
	agg, _, path, err := route.CompilePipeline(accounts.Aggregation{ID: "mine", Document: doc}, nil, "hello", map[string]string{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != "Default" || agg.Members[0].Model != "general" {
		t.Fatalf("path=%s members=%+v", path, agg.Members)
	}
	labels := map[string]string{"qoder||small": "plan"}
	agg, _, path, err = route.CompilePipeline(accounts.Aggregation{ID: "mine", Document: doc}, nil, "hello", labels, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != "Plan" || agg.Members[0].Model != "planner" {
		t.Fatalf("label path=%s members=%+v", path, agg.Members)
	}
}

func TestPipelineNestedGroupKeepsInnerOrder(t *testing.T) {
	inner := `{
	  "version": 1,
	  "steps": [
	    {"id":"z","kind":"member","provider":"qoder","model":"model-z"},
	    {"id":"a","kind":"member","provider":"qoder","model":"model-a"}
	  ]
	}`
	outer := `{
	  "version": 1,
	  "steps": [
	    {"id":"g","kind":"group","aggregation_id":"inner","weight":5},
	    {"id":"tail","kind":"member","provider":"trae","model":"tail"}
	  ]
	}`
	catalog := map[string]accounts.Aggregation{
		"inner": {ID: "inner", Enabled: true, Strategy: accounts.AggregationRoundRobin, Document: inner},
	}
	_, seats, _, err := route.CompilePipeline(accounts.Aggregation{ID: "outer", Document: outer, Strategy: accounts.AggregationPriority}, catalog, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(seats) != 2 || seats[0].Kind != "group" || seats[0].GroupStrategy != accounts.AggregationRoundRobin {
		t.Fatalf("seats = %+v", seats)
	}
	if len(seats[0].GroupMembers) != 2 || seats[0].GroupMembers[0].Model != "model-z" || seats[0].GroupMembers[1].Model != "model-a" {
		t.Fatalf("inner = %+v", seats[0].GroupMembers)
	}
	if seats[1].Member.Model != "tail" {
		t.Fatalf("tail = %+v", seats[1])
	}
}

func TestPipelineNormalizesRawMemberSpelling(t *testing.T) {
	doc := `{"version":1,"steps":[{"id":"m","kind":"member","provider":"Qoder","region":"GL","model":"qoder/model-a"},{"id":"c","kind":"branch","classifier":{"provider":"Qoder","model":"qoder/small"},"paths":[{"id":"p","label":"Plan","intent":"plan","steps":[{"id":"pm","kind":"member","provider":"WorkBuddy","model":"workbuddy/model-b"}]}]}]}`
	canonical, members, err := route.CollectPipeline("mine", doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 {
		t.Fatalf("members = %+v", members)
	}
	for _, member := range members {
		if member.Provider != strings.ToLower(member.Provider) || strings.Contains(member.Model, "/") {
			t.Fatalf("member was not normalized: %+v", member)
		}
	}
	if !strings.Contains(canonical, `"provider":"qoder"`) || strings.Contains(canonical, "Qoder") || strings.Contains(canonical, "qoder/model-a") {
		t.Fatalf("canonical document still carries raw spelling: %s", canonical)
	}
	agg, _, _, err := route.CompilePipeline(accounts.Aggregation{ID: "mine", Document: canonical}, nil, "", map[string]string{"qoder||small": "plan"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(agg.Members) != 2 || agg.Members[0].Provider != "qoder" || agg.Members[0].Model != "model-a" || agg.Members[1].Provider != "workbuddy" || agg.Members[1].Model != "model-b" {
		t.Fatalf("compiled normalized members = %+v", agg.Members)
	}
}

func TestPipelineExpandsCheckedAccountsInOrder(t *testing.T) {
	doc := `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"model-a","account_ids":["b"," a ","b"]}]}`
	canonical, members, err := route.CollectPipeline("mine", doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members[0].AccountID != "b" || members[1].AccountID != "a" {
		t.Fatalf("members = %+v", members)
	}
	if strings.Contains(canonical, "account_ids") || !strings.Contains(canonical, `"id":"m-acct1"`) || !strings.Contains(canonical, `"account_id":"a"`) {
		t.Fatalf("canonical document did not expand seats: %s", canonical)
	}
}

func TestPipelineRejectsCycleDepthAndLogicalClassifier(t *testing.T) {
	cycle := `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"self"}]}`
	if _, _, err := route.CollectPipeline("self", cycle, map[string]accounts.Aggregation{"self": {ID: "self", Enabled: true}}); err == nil {
		t.Fatal("expected cycle")
	}
	deep := `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"a"}]}`
	catalog := map[string]accounts.Aggregation{
		"a": {ID: "a", Enabled: true, Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"b"}]}`},
		"b": {ID: "b", Enabled: true, Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"c"}]}`},
		"c": {ID: "c", Enabled: true, Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"d"}]}`},
		"d": {ID: "d", Enabled: true, Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"m"}]}`},
	}
	if _, _, err := route.CollectPipeline("root", deep, catalog); err == nil {
		t.Fatal("expected depth limit")
	}
	bad := `{"version":1,"steps":[{"id":"b","kind":"branch","classifier":{"provider":"aggregation","model":"mine"},"paths":[{"id":"p","label":"P","steps":[{"id":"m","kind":"member","provider":"qoder","model":"m"}]}]}]}`
	if _, _, err := route.CollectPipeline("mine", bad, nil); err == nil {
		t.Fatal("expected concrete classifier")
	}
}

func TestPipelineSeatGroupKeepsCardAccountsTogether(t *testing.T) {
	doc := `{"version":1,"steps":[
	  {"id":"b1","kind":"member","provider":"workbuddy","model":"m-b","account_ids":["w1","w2","w3"]},
	  {"id":"b2","kind":"member","provider":"trae","model":"m-t"},
	  {"id":"b3","kind":"member","provider":"custom","model":"m-c","account_ids":["c1","c2"]}
	]}`
	agg, _, _, err := route.CompilePipeline(accounts.Aggregation{ID: "mine", Document: doc, Strategy: accounts.AggregationPriority}, nil, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(agg.Members) != 6 {
		t.Fatalf("members = %d, want 6 (3+1+2): %+v", len(agg.Members), agg.Members)
	}
	// b1's three expanded accounts share one group.
	g1 := agg.Members[0].SeatGroup
	if g1 == 0 || agg.Members[1].SeatGroup != g1 || agg.Members[2].SeatGroup != g1 {
		t.Fatalf("b1 accounts must share one SeatGroup: %+v", agg.Members[:3])
	}
	// b2 wildcard is its own distinct group.
	if agg.Members[3].SeatGroup == 0 || agg.Members[3].SeatGroup == g1 {
		t.Fatalf("b2 must be a distinct grouped seat: %+v", agg.Members[3])
	}
	// b3's two accounts share a third group, distinct from both.
	g3 := agg.Members[4].SeatGroup
	if g3 == 0 || g3 == g1 || g3 == agg.Members[3].SeatGroup || agg.Members[5].SeatGroup != g3 {
		t.Fatalf("b3 accounts must share a distinct SeatGroup: %+v", agg.Members[4:])
	}
}

func TestPipelineSeatGroupIsNotSerialized(t *testing.T) {
	doc := `{"version":1,"steps":[{"id":"b1","kind":"member","provider":"qoder","model":"m-a","account_ids":["a1","a2"]}]}`
	canonical, _, err := route.CollectPipeline("mine", doc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(canonical, "seat_group") || strings.Contains(canonical, "SeatGroup") {
		t.Fatalf("SeatGroup must stay compile-time only, got %s", canonical)
	}
}

func TestCompilePipelineHonorsRegionScopedGrants(t *testing.T) {
	doc := `{"version":1,"steps":[
	  {"id":"g","kind":"member","provider":"workbuddy","region":"global","model":"m"},
	  {"id":"c","kind":"member","provider":"workbuddy","region":"cn","model":"m"},
	  {"id":"w","kind":"member","provider":"workbuddy","model":"regional-model"},
	  {"id":"q","kind":"member","provider":"qoder","region":"cn","model":"m"}
	]}`
	agg, seats, _, err := route.CompilePipeline(
		accounts.Aggregation{ID: "pool", Document: doc, Strategy: accounts.AggregationPriority},
		nil, "", nil, []string{"workbuddy:cn"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if seats != nil {
		t.Fatalf("flat path should not become seats: %+v", seats)
	}
	if len(agg.Members) != 2 || agg.Members[0].Provider != "workbuddy" || agg.Members[0].Region != "cn" ||
		agg.Members[1].Provider != "workbuddy" || agg.Members[1].Region != "" || agg.Members[1].Model != "regional-model" {
		t.Fatalf("region-scoped grant must keep the CN and unpinned members, got %+v", agg.Members)
	}
}
