package workbuddy

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestApplyChatReasoningKeepsNestedObjectForGLM(t *testing.T) {
	obj := map[string]any{}
	applyChatReasoning(obj, translate.ChatRequest{Model: "glm-5.3", ReasoningEffort: json.RawMessage(`"high"`)}, "", providers.ModelCapabilities{
		ReasoningOptions: []string{"none", "low", "high", "xhigh"},
		ReasoningDefault: "high",
	})
	reasoning, _ := obj["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Fatalf("glm reasoning=%v", obj["reasoning"])
	}
	if _, ok := reasoning["summary"]; ok {
		t.Fatalf("must not invent summary: %v", reasoning)
	}
	for _, key := range []string{"reasoning_effort", "reasoning_summary", "verbosity"} {
		if _, ok := obj[key]; ok {
			t.Fatalf("glm unexpectedly set %s=%v", key, obj[key])
		}
	}
}

func TestApplyChatReasoningUsesOfficialFieldsForDeepseekFlash(t *testing.T) {
	caps := providers.ModelCapabilities{
		ReasoningOptions:   []string{"high"},
		ReasoningDefault:   "high",
		CanDisableThinking: false,
	}
	for _, model := range []string{
		"deepseek-v4.1-flash",
		"DeepSeek_V4.1_Flash",
		"workbuddy/deepseek-v4.1-flash",
		"deepseek-v4-flash",
		"deepseek-v4-pro",
		"workbuddy/deepseek-v4-pro",
		"deep-model",
	} {
		obj := map[string]any{"reasoning": map[string]any{"effort": "stale"}}
		applyChatReasoning(obj, translate.ChatRequest{Model: model}, "", caps)
		if _, ok := obj["reasoning"]; ok {
			t.Fatalf("%s kept nested reasoning: %v", model, obj["reasoning"])
		}
		if obj["reasoning_effort"] != "high" {
			t.Fatalf("%s official fields=%v", model, obj)
		}
		if _, ok := obj["reasoning_summary"]; ok {
			t.Fatalf("%s must not invent reasoning_summary", model)
		}
		if _, ok := obj["verbosity"]; ok {
			t.Fatalf("%s must not invent verbosity", model)
		}
	}
}

func TestApplyChatReasoningDeepseekUsesCatalogDefault(t *testing.T) {
	obj := map[string]any{}
	// Without onlyReasoning lock (CanDisableThinking unset/true path), omit invents nothing.
	applyChatReasoning(obj, translate.ChatRequest{Model: "deepseek-v4.1-flash"}, "", providers.ModelCapabilities{
		ReasoningOptions:   []string{"high"},
		ReasoningDefault:   "high",
		CanDisableThinking: true,
	})
	if _, ok := obj["reasoning_effort"]; ok {
		t.Fatalf("must not invent catalog default: %v", obj["reasoning_effort"])
	}
	// onlyReasoning lock still fills when thinking cannot be disabled.
	applyChatReasoning(obj, translate.ChatRequest{Model: "deepseek-v4.1-flash"}, "", providers.ModelCapabilities{
		ReasoningOptions:   []string{"high"},
		ReasoningDefault:   "high",
		CanDisableThinking: false,
	})
	if obj["reasoning_effort"] != "high" {
		t.Fatalf("onlyReasoning lock effort=%v", obj["reasoning_effort"])
	}
}

// Regression for #321: a catalog that advertises "max" receives "max"
// upstream instead of a silent downgrade to "xhigh".
func TestApplyChatReasoningKeepsAdvertisedMax(t *testing.T) {
	caps := providers.ModelCapabilities{
		ReasoningOptions: []string{"low", "high", "max"},
		ReasoningDefault: "max",
	}
	obj := map[string]any{}
	if got := applyChatReasoning(obj, translate.ChatRequest{Model: "glm-5.3", ReasoningEffort: json.RawMessage(`"max"`)}, "", caps); got != "max" {
		t.Fatalf("resolved level=%q", got)
	}
	reasoning, _ := obj["reasoning"].(map[string]any)
	if reasoning["effort"] != "max" {
		t.Fatalf("reasoning=%v", obj["reasoning"])
	}
	obj = map[string]any{}
	applyChatReasoning(obj, translate.ChatRequest{Model: "deepseek-v4-pro", ReasoningEffort: json.RawMessage(`"max"`)}, "", caps)
	if obj["reasoning_effort"] != "max" {
		t.Fatalf("top-level reasoning_effort=%v", obj["reasoning_effort"])
	}
}
