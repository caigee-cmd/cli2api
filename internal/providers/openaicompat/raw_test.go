package openaicompat

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestPrepareChatBodyOmitsNullAndGatewayOnly(t *testing.T) {
	raw := []byte(`{
		"model":"client",
		"stream":false,
		"temperature":null,
		"max_tokens":null,
		"top_p":null,
		"is_reasoning":false,
		"enable_thinking":true,
		"max_input_tokens":128000,
		"is_max_mode":true,
		"metadata":{"keep":1},
		"messages":[
			{"role":"system","content":"rules"},
			{"role":"user","content":"hi"}
		]
	}`)
	out, err := PrepareChatBody(raw, "upstream", true)
	if err != nil {
		t.Fatalf("PrepareChatBody: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["model"] != "upstream" || got["stream"] != true {
		t.Fatalf("model/stream = %#v", got)
	}
	if _, ok := got["metadata"].(map[string]any); !ok {
		t.Fatalf("metadata dropped: %#v", got)
	}
	for _, key := range []string{
		"temperature", "max_tokens", "top_p",
		"is_reasoning", "enable_thinking", "max_input_tokens", "is_max_mode",
	} {
		if _, ok := got[key]; ok {
			t.Fatalf("pass-through must omit %s: %#v", key, got[key])
		}
	}
	messages, _ := got["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("harness system must pass through: %#v", messages)
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "rules" {
		t.Fatalf("system message lost: %#v", first)
	}
}

func TestPrepareChatBodyPreservesClientStreamOptions(t *testing.T) {
	raw := []byte(`{
		"model":"client",
		"stream":true,
		"stream_options":{"include_usage":true},
		"messages":[{"role":"user","content":"hi"}]
	}`)
	out, err := PrepareChatBody(raw, "upstream", true)
	if err != nil {
		t.Fatalf("PrepareChatBody: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	opts, ok := got["stream_options"].(map[string]any)
	if !ok || opts["include_usage"] != true {
		t.Fatalf("stream_options not preserved: %#v", got)
	}
}

func TestPrepareChatBodyPreservesUnknownNullField(t *testing.T) {
	raw := []byte(`{
		"model":"client",
		"stream":true,
		"stop":null,
		"x_vendor_extension":null,
		"messages":[{"role":"user","content":"hi"}]
	}`)
	out, err := PrepareChatBody(raw, "upstream", true)
	if err != nil {
		t.Fatalf("PrepareChatBody: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, ok := got["stop"]; ok {
		t.Fatalf("known null sampling field must be omitted: %#v", got)
	}
	value, ok := got["x_vendor_extension"]
	if !ok || string(bytes.TrimSpace(value)) != "null" {
		t.Fatalf("unknown null field must survive: %#v", got)
	}
}

func TestPrepareChatBodyWithCeilingClampsTokenMembers(t *testing.T) {
	raw := json.RawMessage(`{"model":"m","messages":[],"max_tokens":500000,"max_completion_tokens":4096}`)
	out, err := PrepareChatBodyWithCeiling(raw, "upstream", true, 128000)
	if err != nil {
		t.Fatalf("PrepareChatBodyWithCeiling: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := string(body["max_tokens"]); got != "128000" {
		t.Fatalf("max_tokens=%s, want 128000", got)
	}
	// A member already inside the ceiling is left exactly as the client sent it.
	if got := string(body["max_completion_tokens"]); got != "4096" {
		t.Fatalf("max_completion_tokens=%s, want 4096", got)
	}
}

func TestPrepareChatBodyWithCeilingLeavesUnboundedBodyAlone(t *testing.T) {
	raw := json.RawMessage(`{"model":"m","messages":[],"max_tokens":500000}`)
	out, err := PrepareChatBodyWithCeiling(raw, "upstream", true, 0)
	if err != nil {
		t.Fatalf("PrepareChatBodyWithCeiling: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := string(body["max_tokens"]); got != "500000" {
		t.Fatalf("max_tokens=%s, want 500000", got)
	}
}

func TestPrepareChatBodyWithCeilingKeepsUnparsableTokenMember(t *testing.T) {
	raw := json.RawMessage(`{"model":"m","messages":[],"max_tokens":"nope"}`)
	out, err := PrepareChatBodyWithCeiling(raw, "upstream", true, 128000)
	if err != nil {
		t.Fatalf("PrepareChatBodyWithCeiling: %v", err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := string(body["max_tokens"]); got != `"nope"` {
		t.Fatalf("max_tokens=%s, want \"nope\"", got)
	}
}
