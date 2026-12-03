package accounts

import (
	"strings"
	"testing"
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
	agg, seats, path, err := CompilePipeline(Aggregation{ID: "mine", Document: doc, Strategy: AggregationPriority}, nil, "please plan this", nil, nil)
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
	agg, _, path, err := CompilePipeline(Aggregation{ID: "mine", Document: doc}, nil, "hello", map[string]string{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != "Default" || agg.Members[0].Model != "general" {
		t.Fatalf("path=%s members=%+v", path, agg.Members)
	}
	labels := map[string]string{"qoder||small": "plan"}
	agg, _, path, err = CompilePipeline(Aggregation{ID: "mine", Document: doc}, nil, "hello", labels, nil)
	if err != nil {
		t.Fatal(err)
	}
	if path != "Plan" || agg.Members[0].Model != "planner" {
		t.Fatalf("label path=%s members=%+v", path, agg.Members)
	}
}

func TestPipelineClassifierVisitsOnlySelectedBranchesAndCachesLabels(t *testing.T) {
	const doc = `{"version":1,"steps":[
	  {"id":"root","kind":"branch","classifier":{"provider":"qoder","model":"classify-root"},"paths":[
	    {"id":"chosen","label":"Chosen","intent":"choose","steps":[
	      {"id":"inner","kind":"group","aggregation_id":"inner"}
	    ]},
	    {"id":"fallback","label":"Fallback","fallback":true,"steps":[
	      {"id":"unused","kind":"branch","classifier":{"provider":"qoder","model":"classify-unused"},"fallback":[
	        {"id":"leaf","kind":"member","provider":"qoder","model":"unused"}
	      ]}
	    ]}
	  ]},
	  {"id":"repeat","kind":"branch","classifier":{"provider":"qoder","model":"classify-root"},"fallback":[
	    {"id":"tail","kind":"member","provider":"qoder","model":"tail"}
	  ]}
	]}`
	const innerDoc = `{"version":1,"steps":[
	  {"id":"inner","kind":"branch","classifier":{"provider":"workbuddy","region":"cn","model":"classify-inner"},"paths":[
	    {"id":"match","label":"Match","keywords":["plan"],"steps":[
	      {"id":"leaf","kind":"member","provider":"qoder","model":"chosen"}
	    ]}
	  ],"fallback":[{"id":"default","kind":"member","provider":"qoder","model":"default"}]}
	]}`
	catalog := map[string]Aggregation{"inner": {ID: "inner", Enabled: true, Document: innerDoc}}
	var visited []string
	agg, _, path, err := CompilePipelineWithClassifier(Aggregation{ID: "outer", Document: doc}, catalog, "please plan", nil, func(target ClassifierTarget) string {
		visited = append(visited, target.Key())
		if target.Model == "classify-root" {
			return "choose"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(visited, ","); got != "qoder||classify-root,workbuddy|cn|classify-inner" {
		t.Fatalf("classifier visits = %s, want only selected and deduplicated targets", got)
	}
	if path != "Chosen" || len(agg.Members) != 2 || agg.Members[0].Model != "chosen" || agg.Members[1].Model != "tail" {
		t.Fatalf("compiled path=%q members=%+v", path, agg.Members)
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
	catalog := map[string]Aggregation{
		"inner": {ID: "inner", Enabled: true, Strategy: AggregationRoundRobin, Document: inner},
	}
	_, seats, _, err := CompilePipeline(Aggregation{ID: "outer", Document: outer, Strategy: AggregationPriority}, catalog, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(seats) != 2 || seats[0].Kind != "group" || seats[0].GroupStrategy != AggregationRoundRobin {
		t.Fatalf("seats = %+v", seats)
	}
	if len(seats[0].GroupMembers) != 2 || seats[0].GroupMembers[0].Model != "model-z" || seats[0].GroupMembers[1].Model != "model-a" {
		t.Fatalf("inner = %+v", seats[0].GroupMembers)
	}
	if seats[1].Member.Model != "tail" {
		t.Fatalf("tail = %+v", seats[1])
	}
}

func TestPipelineKeepsLegacyGroupTiersWithoutChangingFlatOrder(t *testing.T) {
	const doc = `{"version":1,"steps":[{"id":"group","kind":"group","aggregation_id":"inner"},{"id":"tail","kind":"member","provider":"qoder","model":"tail"}]}`
	inner := Aggregation{ID: "inner", Enabled: true, Strategy: AggregationPriority, Members: []AggregationMember{
		{Provider: "qoder", Model: "a", Priority: 4},
		{Provider: "qoder", Model: "b", Priority: 4},
		{Provider: "qoder", Model: "c", Priority: 7},
	}}
	agg, seats, _, err := CompilePipeline(Aggregation{ID: "outer", Document: doc, Strategy: AggregationPriority}, map[string]Aggregation{inner.ID: inner}, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(seats) != 2 || len(seats[0].GroupMembers) != 3 || len(agg.Members) != 4 {
		t.Fatalf("seats = %+v, members = %+v", seats, agg.Members)
	}
	for i, want := range []int{4, 4, 7} {
		if got := seats[0].GroupMembers[i].Priority; got != want {
			t.Fatalf("group member %d priority = %d, want %d", i, got, want)
		}
	}
	for i, want := range []string{"a", "b", "c", "tail"} {
		if got := agg.Members[i]; got.Model != want || got.Priority != i {
			t.Fatalf("flat member %d = %+v, want %s at sequence %d", i, got, want, i)
		}
	}
}

func TestPipelineNormalizesRawMemberSpelling(t *testing.T) {
	doc := `{"version":1,"steps":[{"id":"m","kind":"member","provider":"Qoder","region":"GL","model":"qoder/model-a"},{"id":"c","kind":"branch","classifier":{"provider":"Qoder","model":"qoder/small"},"paths":[{"id":"p","label":"Plan","intent":"plan","steps":[{"id":"pm","kind":"member","provider":"WorkBuddy","model":"workbuddy/model-b"}]}]}]}`
	canonical, members, err := CollectPipeline("mine", doc, nil)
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
	agg, _, _, err := CompilePipeline(Aggregation{ID: "mine", Document: canonical}, nil, "", map[string]string{"qoder||small": "plan"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(agg.Members) != 2 || agg.Members[0].Provider != "qoder" || agg.Members[0].Model != "model-a" || agg.Members[1].Provider != "workbuddy" || agg.Members[1].Model != "model-b" {
		t.Fatalf("compiled normalized members = %+v", agg.Members)
	}
}

func TestPipelineExpandsCheckedAccountsInOrder(t *testing.T) {
	doc := `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"model-a","account_ids":["b"," a ","b"]}]}`
	canonical, members, err := CollectPipeline("mine", doc, nil)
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
	if _, _, err := CollectPipeline("self", cycle, map[string]Aggregation{"self": {ID: "self", Enabled: true}}); err == nil {
		t.Fatal("expected cycle")
	}
	deep := `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"a"}]}`
	catalog := map[string]Aggregation{
		"a": {ID: "a", Enabled: true, Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"b"}]}`},
		"b": {ID: "b", Enabled: true, Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"c"}]}`},
		"c": {ID: "c", Enabled: true, Document: `{"version":1,"steps":[{"id":"g","kind":"group","aggregation_id":"d"}]}`},
		"d": {ID: "d", Enabled: true, Document: `{"version":1,"steps":[{"id":"m","kind":"member","provider":"qoder","model":"m"}]}`},
	}
	if _, _, err := CollectPipeline("root", deep, catalog); err == nil {
		t.Fatal("expected depth limit")
	}
	bad := `{"version":1,"steps":[{"id":"b","kind":"branch","classifier":{"provider":"aggregation","model":"mine"},"paths":[{"id":"p","label":"P","steps":[{"id":"m","kind":"member","provider":"qoder","model":"m"}]}]}]}`
	if _, _, err := CollectPipeline("mine", bad, nil); err == nil {
		t.Fatal("expected concrete classifier")
	}
}

func TestPipelineRegionSelectorsAgreeBetweenSaveAndCompile(t *testing.T) {
	const raw = `{"steps":[{"id":"intent","kind":"branch",
	  "classifier":{"provider":"Qoder","model":"qoder/qoder-global/label"},
	  "paths":[{"id":"cn","label":"China","intent":"cn","steps":[
	    {"id":"member","kind":"member","provider":"workbuddy","model":"workbuddy-cn/upstream","account_ids":["cn-b","cn-a"]}]}],
	  "fallback":[{"id":"def","kind":"member","provider":"command","model":"command/org/upstream"}]}]}`
	// A group sharing a provider name cannot turn a concrete classifier into
	// a reference to the group (even if that group is disabled).
	catalog := map[string]Aggregation{"qoder": {ID: "qoder"}}
	canonical, members, err := CollectPipeline("team/review", raw, catalog)
	if err != nil || len(members) != 3 || members[0].Region != "cn" || members[0].Model != "upstream" || members[2].Model != "org/upstream" {
		t.Fatalf("stored model targets = %+v, %v", members, err)
	}
	for _, doc := range []string{raw, canonical} {
		group := Aggregation{ID: "team/review", Document: doc}
		got, _, path, err := CompilePipelineWithClassifier(group, catalog, "hi", nil, func(target ClassifierTarget) string {
			if target.Key() != "qoder|global|label" {
				t.Errorf("classifier target = %+v", target)
			}
			return "cn"
		})
		if err != nil || path != "China" || len(got.Members) != 2 || got.Members[0] != members[0] || got.Members[1] != members[1] {
			t.Fatalf("path = %q, targets = %+v, %v", path, got.Members, err)
		}
		if _, _, _, err := CompilePipeline(group, catalog, "hi", map[string]string{"qoder|global|label": "cn"}, map[string]bool{"command": true}); err == nil {
			t.Fatal("filtered selected path fell through to a different branch")
		}
	}

	for _, conflict := range []string{
		strings.Replace(raw, `"model":"qoder/qoder-global/label"`, `"model":"qoder-cn/qoder-global/label"`, 1),
		strings.Replace(raw, `"model":"workbuddy-cn/upstream"`, `"region":"global","model":"workbuddy-cn/upstream"`, 1),
	} {
		if _, _, err := CollectPipeline("team/review", conflict, catalog); err == nil || !strings.Contains(err.Error(), "conflicts") {
			t.Fatalf("saved conflicting target: %v", err)
		}
		if _, _, _, err := CompilePipeline(Aggregation{ID: "team/review", Document: conflict}, catalog, "hi", map[string]string{"qoder|global|label": "cn"}, nil); err == nil || !strings.Contains(err.Error(), "conflicts") {
			t.Fatalf("compiled conflicting target: %v", err)
		}
	}
}

func TestPipelineConflictingDefaultsRejectNewWritesButKeepLegacyRoute(t *testing.T) {
	const mixed = `{"steps":[{"id":"choose","kind":"branch","paths":[
	  {"id":"old","label":"First","fallback":true,"steps":[{"kind":"member","provider":"qoder","model":"first"}]}],
	  "fallback":[{"kind":"member","provider":"qoder","model":"unreachable"}]}]}`
	const repeated = `{"steps":[{"id":"choose","kind":"branch","paths":[
	  {"id":"old","label":"First","fallback":true,"steps":[{"kind":"member","provider":"qoder","model":"first"}]},
	  {"id":"second","label":"Second","fallback":true,"steps":[{"kind":"member","provider":"qoder","model":"unreachable"}]}]}]}`
	for _, doc := range []string{mixed, repeated} {
		if _, _, err := CollectPipeline("child", doc, nil); err == nil || !strings.Contains(err.Error(), "more than one fallback path") {
			t.Fatalf("saved duplicate defaults: %v", err)
		}
		child := Aggregation{ID: "child", Document: doc, Enabled: true}
		compiled, _, path, err := CompilePipeline(child, nil, "hi", nil, nil)
		if err != nil || path != "First" || len(compiled.Members) != 1 || compiled.Members[0].Model != "first" {
			t.Fatalf("legacy defaults changed: %q, %+v, %v", path, compiled.Members, err)
		}
		_, members, err := CollectPipeline("parent", `{"steps":[{"kind":"group","aggregation_id":"child"}]}`, map[string]Aggregation{"child": child})
		if err != nil || len(members) != 1 || members[0].Model != "first" {
			t.Fatalf("legacy child leaked an unreachable default into parent: %+v, %v", members, err)
		}
	}
}
