package openaicompat

import (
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
	out, err := PrepareChatBody(raw, "upstream", true, true)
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
	if len(messages) != 1 {
		t.Fatalf("DropSystemPrompt must omit system turn: %#v", messages)
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "user" {
		t.Fatalf("kept message = %#v", first)
	}
}

func TestPrepareChatBodyPreservesClientStreamOptions(t *testing.T) {
	raw := []byte(`{
		"model":"client",
		"stream":true,
		"stream_options":{"include_usage":true},
		"messages":[{"role":"user","content":"hi"}]
	}`)
	out, err := PrepareChatBody(raw, "upstream", true, false)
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

func TestDropSystemPromptSkipsRemarshalWhenUnchanged(t *testing.T) {
	raw := []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}],"x_keep":1}`)
	out, err := DropSystemPrompt(raw)
	if err != nil {
		t.Fatalf("DropSystemPrompt: %v", err)
	}
	if string(out) != string(raw) {
		t.Fatalf("no system/developer turns must keep original bytes, got %s", out)
	}
}
