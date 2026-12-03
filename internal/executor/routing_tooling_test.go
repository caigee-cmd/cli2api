package executor

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func strictToolingRequest(t *testing.T) toolcall.Request {
	t.Helper()
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"run","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]},"strict":true}}]`), json.RawMessage(`"required"`), boolPointer(false), toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestToolingCapabilityMatrixAcrossAllProviders(t *testing.T) {
	type expectation struct {
		choices     []toolcall.ChoiceMode
		parallelOff bool
		strict      bool
	}
	// This table is deliberately independent of providers.ToolProfileFor: it is
	// the routing contract the adapters are expected to satisfy, not a copy of
	// whatever the profile currently returns.
	want := map[string]expectation{
		"qoder":       {allChoicesForTest(), true, true},
		"workbuddy":   {allChoicesForTest(), false, false},
		"trae":        {allChoicesForTest(), false, false},
		"devin":       {allChoicesForTest(), false, false},
		"command":     {[]toolcall.ChoiceMode{toolcall.ChoiceAuto}, false, false},
		"codex":       {allChoicesForTest(), false, false},
		"meta":        {allChoicesForTest(), false, false},
		"zhipu":       {allChoicesForTest(), false, true},
		"kimi":        {allChoicesForTest(), false, true},
		"codearts":    {allChoicesForTest(), false, true},
		"qwenwork":    {[]toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone}, false, false},
		"kiro":        {[]toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone}, false, false},
		"doubaowork":  {allChoicesForTest(), false, false},
		"minimaxcode": {allChoicesForTest(), false, false},
		"opencode":    {allChoicesForTest(), false, false},
	}
	tools := map[bool]json.RawMessage{
		false: json.RawMessage(`[{"type":"function","function":{"name":"run","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]}}}]`),
		true:  json.RawMessage(`[{"type":"function","function":{"name":"run","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]},"strict":true}}]`),
	}
	choices := map[toolcall.ChoiceMode]json.RawMessage{
		toolcall.ChoiceUnspecified: nil,
		toolcall.ChoiceAuto:        json.RawMessage(`"auto"`),
		toolcall.ChoiceNone:        json.RawMessage(`"none"`),
		toolcall.ChoiceRequired:    json.RawMessage(`"required"`),
		toolcall.ChoiceNamed:       json.RawMessage(`{"type":"function","function":{"name":"run"}}`),
	}
	for _, provider := range []string{"qoder", "workbuddy", "trae", "devin", "command", "codex", "meta", "zhipu", "kimi", "codearts", "qwenwork", "kiro", "doubaowork", "minimaxcode", "opencode"} {
		expected, ok := want[provider]
		if !ok {
			t.Fatalf("missing independent contract for %s", provider)
		}
		for mode, choice := range choices {
			for _, parallel := range []*bool{nil, boolPointer(true), boolPointer(false)} {
				for _, strict := range []bool{false, true} {
					request, err := canonicalTooling(translate.ChatRequest{Tools: tools[strict], ToolChoice: choice, ParallelToolCalls: parallel}, nil)
					if err != nil {
						t.Fatalf("%s/%s/%v/%v parse: %v", provider, mode, parallel, strict, err)
					}
					choiceOK := mode == toolcall.ChoiceUnspecified
					for _, supported := range expected.choices {
						choiceOK = choiceOK || supported == mode
					}
					wantOK := choiceOK &&
						(parallel == nil || *parallel || expected.parallelOff) &&
						(!strict || expected.strict)
					item := Item{Provider: provider}
					if got := (ChatExecutor{}).itemSupportsTooling(item, "m", request); got != wantOK {
						t.Fatalf("%s choice=%s parallel=%v strict=%v got=%v want=%v expected=%+v", provider, mode, parallel, strict, got, wantOK, expected)
					}
				}
			}
		}
	}
}

func allChoicesForTest() []toolcall.ChoiceMode {
	return []toolcall.ChoiceMode{toolcall.ChoiceAuto, toolcall.ChoiceNone, toolcall.ChoiceRequired, toolcall.ChoiceNamed}
}

func TestModelCatalogToolCapabilityFiltersRouting(t *testing.T) {
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"run","parameters":{"type":"object"}}}]`), nil, nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	e := ChatExecutor{}
	withTools := Item{Provider: "qoder", NoToolsModels: []string{"qoder/text-only"}}
	if !e.itemSupportsTooling(withTools, "qoder/chat-model", request) {
		t.Fatal("a model without a negative catalog fact must stay fail-open")
	}
	withoutTools := Item{Provider: "qoder", NoToolsModels: []string{"qoder/text-only"}}
	if e.itemSupportsTooling(withoutTools, "qoder/text-only", request) {
		t.Fatal("a model whose catalog declares no tools must not be routed with tools")
	}
}

func TestPlainRouteRejectsProviderWithoutToolCapability(t *testing.T) {
	e := ChatExecutor{Pool: aggTestPool()}
	loop := e.newRouteLoop(RouteInput{ProviderFilter: "workbuddy", Tooling: strictToolingRequest(t)}, "model-b", nil)
	if loop.lastErr == nil || loop.attempts != 0 {
		t.Fatalf("loop = attempts:%d lastErr:%v", loop.attempts, loop.lastErr)
	}
	if !strings.Contains(loop.lastErr.Error(), "cannot enforce") {
		t.Fatalf("tool capability error = %v", loop.lastErr)
	}
	if _, _, err := loop.pickNextReserved(e); err == nil {
		t.Fatal("a rejected tool request must not reserve an account")
	}
}

func TestPlainRoutePicksProviderThatSupportsToolPolicy(t *testing.T) {
	e := ChatExecutor{Pool: aggTestPool()}
	loop := e.newRouteLoop(RouteInput{ProviderFilter: "qoder", Tooling: strictToolingRequest(t)}, "model-a", nil)
	if loop.lastErr != nil || loop.attempts != 1 {
		t.Fatalf("loop = attempts:%d lastErr:%v", loop.attempts, loop.lastErr)
	}
	target, _, err := loop.pickNextReserved(e)
	if err != nil {
		t.Fatal(err)
	}
	if target.provider() != "qoder" || target.memberModel != "model-a" {
		t.Fatalf("target = %+v", target)
	}
}

func TestAggregateSkipsMembersThatCannotEnforceToolPolicy(t *testing.T) {
	e := ChatExecutor{Pool: aggTestPool()}
	plan := aggPlan(
		accounts.AggregationMember{Provider: "qoder", Model: "model-a", Priority: 0},
		accounts.AggregationMember{Provider: "workbuddy", Model: "model-b", Priority: 1},
	)
	loop := e.newRouteLoop(RouteInput{AggregatePlan: plan, PublicModel: plan.ID, Tooling: strictToolingRequest(t)}, plan.ID, nil)
	if loop.lastErr != nil {
		t.Fatalf("aggregate must keep the capable member: %v", loop.lastErr)
	}
	target, _, err := loop.pickNextReserved(e)
	if err != nil {
		t.Fatal(err)
	}
	if target.provider() != "qoder" || target.memberModel != "model-a" {
		t.Fatalf("aggregate picked %s/%s, want qoder/model-a", target.provider(), target.memberModel)
	}
}

func TestAggregateFailsWhenNoMemberCanEnforceToolPolicy(t *testing.T) {
	e := ChatExecutor{Pool: aggTestPool()}
	plan := aggPlan(
		accounts.AggregationMember{Provider: "workbuddy", Model: "model-b", Priority: 0},
		accounts.AggregationMember{Provider: "trae", Model: "model-c", Priority: 1},
	)
	loop := e.newRouteLoop(RouteInput{AggregatePlan: plan, PublicModel: plan.ID, Tooling: strictToolingRequest(t)}, plan.ID, nil)
	if loop.lastErr == nil || loop.attempts != 0 {
		t.Fatalf("aggregate without capable members = attempts:%d lastErr:%v", loop.attempts, loop.lastErr)
	}
	if !strings.Contains(loop.lastErr.Error(), "cannot enforce") {
		t.Fatalf("tool capability error = %v", loop.lastErr)
	}
}

func TestPinnedProviderWithoutToolCapabilityIsRejected(t *testing.T) {
	e := ChatExecutor{Pool: aggTestPool()}
	loop := e.newRouteLoop(RouteInput{Prefer: "workbuddy", Tooling: strictToolingRequest(t)}, "model-b", nil)
	if loop.lastErr == nil || loop.attempts != 0 {
		t.Fatalf("pinned loop = attempts:%d lastErr:%v", loop.attempts, loop.lastErr)
	}
}
