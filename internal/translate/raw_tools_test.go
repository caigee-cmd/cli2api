package translate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizeOpenAIChatBodyRewritesDeclaredToolNames(t *testing.T) {
	raw := json.RawMessage(`{
		"model":"m",
		"unknown":{"keep":true},
		"tools":[
			{"type":"function","function":{"name":"foo.bar","parameters":{"type":"object"}}},
			{"type":"function","function":{"name":"foo-bar","parameters":{"type":"object"}}}
		],
		"tool_choice":"foo.bar",
		"messages":[
			{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"foo.bar","arguments":"{}"}}]}
		]
	}`)
	out, reverse := SanitizeOpenAIChatBody(raw)
	if len(reverse) != 1 || reverse["foo_bar"] != "foo.bar" {
		t.Fatalf("reverse map = %+v", reverse)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := body["unknown"].(map[string]any); !ok {
		t.Fatalf("unknown top-level field dropped: %+v", body)
	}
	tools := body["tools"].([]any)
	first := tools[0].(map[string]any)["function"].(map[string]any)
	if first["name"] != "foo_bar" {
		t.Fatalf("declared name = %v", first["name"])
	}
	choice := body["tool_choice"]
	if choice != "foo_bar" {
		t.Fatalf("tool_choice name = %v", choice)
	}
	messages := body["messages"].([]any)
	call := messages[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if call["name"] != "foo_bar" {
		t.Fatalf("historical tool call name = %v", call["name"])
	}
}

func TestRewriteAnthropicMessagesBodyPreservesCacheControl(t *testing.T) {
	raw := json.RawMessage(`{
		"model":"client",
		"stream":false,
		"metadata":{"trace":"keep"},
		"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral"}}],
		"tools":[{"name":"foo.bar","input_schema":{"type":"object"}}],
		"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"foo.bar","input":{}}]}]
	}`)
	out, reverse := RewriteAnthropicMessagesBody(raw, "upstream", true)
	if len(reverse) != 1 || reverse["foo_bar"] != "foo.bar" {
		t.Fatalf("reverse map = %+v", reverse)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["model"] != "upstream" || body["stream"] != true {
		t.Fatalf("model/stream = %+v", body)
	}
	if _, ok := body["metadata"].(map[string]any); !ok {
		t.Fatalf("metadata dropped: %+v", body)
	}
	system := body["system"].([]any)[0].(map[string]any)
	if _, ok := system["cache_control"].(map[string]any); !ok {
		t.Fatalf("cache_control dropped: %+v", system)
	}
	tool := body["tools"].([]any)[0].(map[string]any)
	if tool["name"] != "foo_bar" {
		t.Fatalf("tool name = %v", tool["name"])
	}
	part := body["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	if part["name"] != "foo_bar" {
		t.Fatalf("tool_use name = %v", part["name"])
	}
}

func TestAnthropicJSONToSSEProducesStreamEvents(t *testing.T) {
	raw := []byte(`{
		"id":"msg_1","type":"message","role":"assistant","model":"claude",
		"content":[
			{"type":"text","text":"hello"},
			{"type":"tool_use","id":"tool_1","name":"read_file","input":{"path":"a"}}
		],
		"stop_reason":"tool_use","stop_sequence":null,
		"usage":{"input_tokens":3,"output_tokens":4}
	}`)
	out, err := AnthropicJSONToSSE(raw, "fallback")
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	text := string(out)
	for _, want := range []string{"event: message_start", "event: content_block_start", "event: content_block_delta", "event: content_block_stop", "event: message_delta", "event: message_stop", `"partial_json":"{\"path\":\"a\"}"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
}
