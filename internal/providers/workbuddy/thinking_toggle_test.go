package workbuddy

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestApplyChatReasoningDisabledThinking(t *testing.T) {
	caps := providers.ModelCapabilities{
		// A realistic deepseek-v4.1-flash catalog: "none" is NOT advertised,
		// CanDisableThinking is false. The none LEVEL would be clamped back to
		// high; the off SWITCH must not be.
		ReasoningOptions:   []string{"low", "high", "max"},
		ReasoningDefault:   "high",
		CanDisableThinking: false,
	}
	disabled := translate.ChatRequest{
		Model:    "deepseek-v4.1-flash",
		Thinking: json.RawMessage(`{"type":"disabled"}`),
	}
	obj := map[string]any{
		"reasoning":         map[string]any{"effort": "stale"},
		"reasoning_effort":  "max",
		"reasoning_summary": "auto",
		"verbosity":         "high",
	}
	if got := applyChatReasoning(obj, disabled, "max", caps); got != "none" {
		t.Fatalf("resolved level=%q want none", got)
	}
	for _, key := range []string{"reasoning", "reasoning_effort", "reasoning_summary", "verbosity"} {
		if _, ok := obj[key]; ok {
			t.Fatalf("disabled thinking kept effort field %s=%v", key, obj[key])
		}
	}
	thinking, ok := obj["thinking"].(map[string]any)
	if !ok || thinking["type"] != providers.DisabledThinkingType {
		t.Fatalf("thinking marker=%v", obj["thinking"])
	}
}

func TestApplyChatReasoningNoneNeverUpgrades(t *testing.T) {
	// A model that declares "none" but cannot turn thinking off must degrade
	// down to the cheapest thinking tier, never up to the model default.
	caps := providers.ModelCapabilities{
		ReasoningOptions:   []string{"none", "medium", "high"},
		ReasoningDefault:   "high",
		CanDisableThinking: false,
	}
	req := translate.ChatRequest{Model: "glm-5.3", ReasoningEffort: json.RawMessage(`"none"`)}
	obj := map[string]any{"reasoning_effort": "stale"}
	if got := applyChatReasoning(obj, req, "", caps); got != "medium" {
		t.Fatalf("resolved level=%q want medium (cheapest thinking tier)", got)
	}
	reasoning, ok := obj["reasoning"].(map[string]any)
	if !ok || reasoning["effort"] != "medium" {
		t.Fatalf("reasoning=%v want effort medium", obj["reasoning"])
	}
}

func TestApplyChatReasoningDisabledDoesNotHijackLevels(t *testing.T) {
	caps := providers.ModelCapabilities{
		ReasoningOptions:   []string{"low", "high", "max"},
		ReasoningDefault:   "high",
		CanDisableThinking: true,
	}
	// Pass-through: enabled thinking with no effort invents nothing. Explicit
	// none degrades to the cheapest declared tier; explicit low is preserved.
	for _, tc := range []struct {
		name       string
		req        translate.ChatRequest
		wantEffort string
	}{
		{"enabled thinking", translate.ChatRequest{
			Model: "deepseek-v4.1-flash", Thinking: json.RawMessage(`{"type":"enabled"}`),
		}, ""},
		{"effort none degrades to lowest declared", translate.ChatRequest{
			Model: "deepseek-v4.1-flash", ReasoningEffort: json.RawMessage(`"none"`),
		}, "low"},
		{"effort low preserved", translate.ChatRequest{
			Model: "deepseek-v4.1-flash", ReasoningEffort: json.RawMessage(`"low"`),
		}, "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := map[string]any{}
			applyChatReasoning(obj, tc.req, "", caps)
			if _, ok := obj["thinking"]; ok {
				t.Fatalf("level path must not set thinking marker: %v", obj)
			}
			got, _ := obj["reasoning_effort"].(string)
			if got != tc.wantEffort {
				t.Fatalf("reasoning_effort=%v want %q", obj["reasoning_effort"], tc.wantEffort)
			}
		})
	}
}
