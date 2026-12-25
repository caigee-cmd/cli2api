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

func TestSanitizeOpenAIChatBodyRewritesHistoricalNamesWithoutTools(t *testing.T) {
	raw := json.RawMessage(`{
		"model":"m",
		"messages":[
			{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"repo.search","arguments":"{}"}}]},
			{"role":"tool","name":"repo.search","tool_call_id":"call_1","content":"done"}
		]
	}`)
	out, reverse := SanitizeOpenAIChatBody(raw)
	if reverse["repo_search"] != "repo.search" {
		t.Fatalf("reverse map = %+v", reverse)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages := body["messages"].([]any)
	call := messages[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if call["name"] != "repo_search" {
		t.Fatalf("historical name = %v: %s", call["name"], out)
	}
	if messages[1].(map[string]any)["name"] != "repo_search" {
		t.Fatalf("tool message name = %v: %s", messages[1].(map[string]any)["name"], out)
	}
}

func TestRewriteAnthropicMessagesBodyRewritesHistoricalToolUseWithoutTools(t *testing.T) {
	raw := json.RawMessage(`{
		"model":"m",
		"messages":[
			{"role":"user","content":"run"},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"repo.search","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"done"}]}
		]
	}`)
	out, reverse, err := RewriteAnthropicMessagesBody(raw, "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	if reverse["repo_search"] != "repo.search" {
		t.Fatalf("reverse map = %+v", reverse)
	}
	if strings.Contains(string(out), "repo.search") {
		t.Fatalf("historical tool_use name not rewritten: %s", out)
	}
	if !strings.Contains(string(out), "repo_search") {
		t.Fatalf("safe name missing: %s", out)
	}
}

func TestRewriteAnthropicMessagesBodyPreservesCacheControl(t *testing.T) {
	raw := json.RawMessage(`{
		"model":"client",
		"stream":false,
		"metadata":{"trace":"keep"},
		"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral"}}],
		"tools":[{"name":"foo.bar","input_schema":{"type":"object"}}],
		"messages":[
			{"role":"user","content":"go"},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"foo.bar","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"done"}]}
		]
	}`)
	out, reverse, err := RewriteAnthropicMessagesBody(raw, "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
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
	part := body["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if part["name"] != "foo_bar" {
		t.Fatalf("tool_use name = %v", part["name"])
	}
}

func TestRewriteAnthropicMessagesBodyRepairsLeadingAssistantAndOrphanResult(t *testing.T) {
	raw := json.RawMessage(`{
		"model":"client",
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"foo.bar","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"missing","content":"old output"}]}
		]
	}`)
	out, _, err := RewriteAnthropicMessagesBody(raw, "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages := body["messages"].([]any)
	first := messages[0].(map[string]any)
	if first["role"] != "user" {
		t.Fatalf("first role = %v, want user: %s", first["role"], out)
	}
	for _, item := range messages {
		message, _ := item.(map[string]any)
		content, _ := message["content"].([]any)
		for _, rawBlock := range content {
			block, _ := rawBlock.(map[string]any)
			if block["type"] == "tool_use" || block["type"] == "tool_result" {
				t.Fatalf("orphan tool block survived: %s", out)
			}
		}
	}
	if !strings.Contains(string(out), "old output") {
		t.Fatalf("orphan result content lost: %s", out)
	}
}

func TestRewriteOpenAIChatBodyRepairsOrphanToolResult(t *testing.T) {
	raw := []byte(`{
		"model":"client","unknown":{"keep":true},
		"messages":[
			{"role":"user","content":"hi"},
			{"role":"tool","tool_call_id":"missing","name":"inspect","content":"old output","tool_result_images":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}],"tool_result_is_error":true}
		]
	}`)
	out, err := RewriteOpenAIChatBody(raw, "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if _, ok := body["unknown"].(map[string]any); !ok {
		t.Fatalf("unknown top-level field dropped: %s", out)
	}
	messages, _ := body["messages"].([]any)
	for _, item := range messages {
		message, _ := item.(map[string]any)
		if message["role"] == "tool" {
			t.Fatalf("orphan tool role survived: %s", out)
		}
	}
	text := string(out)
	if strings.Contains(text, "tool_result_is_error") || strings.Contains(text, "tool_result_images") {
		t.Fatalf("gateway-only fields survived: %s", out)
	}
	if !strings.Contains(text, "https://example.com/a.png") || !strings.Contains(text, "old output") {
		t.Fatalf("tool result output lost: %s", out)
	}
}

func TestRewriteOpenAIChatBodyRepairsIncompleteRound(t *testing.T) {
	raw := []byte(`{
		"model":"client",
		"messages":[
			{"role":"user","content":"run two"},
			{"role":"assistant","content":"calling","tool_calls":[
				{"id":"t1","type":"function","function":{"name":"one","arguments":"{}"}},
				{"id":"t2","type":"function","function":{"name":"two","arguments":"{}"}}
			]},
			{"role":"tool","tool_call_id":"t1","content":"first"}
		]
	}`)
	out, err := RewriteOpenAIChatBody(raw, "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	messages, _ := body["messages"].([]any)
	toolIDs := map[string]string{}
	sawCalls := false
	for _, item := range messages {
		message, _ := item.(map[string]any)
		switch message["role"] {
		case "assistant":
			calls, _ := message["tool_calls"].([]any)
			if len(calls) != 2 {
				t.Fatalf("incomplete round must keep tool_calls: %s", out)
			}
			sawCalls = true
		case "tool":
			id, _ := message["tool_call_id"].(string)
			content, _ := message["content"].(string)
			toolIDs[id] = content
		case "user":
			content, _ := message["content"].(string)
			if strings.Contains(content, "[tool result") {
				t.Fatalf("incomplete round must not flatten to user prose: %s", out)
			}
		}
	}
	if !sawCalls {
		t.Fatalf("assistant tool_calls missing: %s", out)
	}
	if toolIDs["t1"] != "first" {
		t.Fatalf("existing tool output lost: %v in %s", toolIDs, out)
	}
	if _, ok := toolIDs["t2"]; !ok {
		t.Fatalf("missing tool result was not stubbed: %v in %s", toolIDs, out)
	}
}

func TestRewriteOpenAIChatBodyKeepsCompleteRoundUnknownFields(t *testing.T) {
	raw := []byte(`{
		"model":"client","cache_control":{"type":"ephemeral"},"large_seed":9007199254740993,
		"messages":[
			{"role":"user","content":"run","future_part":{"keep":true}},
			{"role":"assistant","content":null,"tool_calls":[{"id":"t1","type":"function","function":{"name":"inspect","arguments":"{\"path\":\"x\"}"}}],"annotations":[{"keep":true}]},
			{"role":"tool","tool_call_id":"t1","content":"done"}
		]
	}`)
	out, err := RewriteOpenAIChatBody(raw, "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{"cache_control", "future_part", "annotations", `"t1"`, `{\"path\":\"x\"}`, "9007199254740993"} {
		if !strings.Contains(text, want) {
			t.Fatalf("complete round lost %q: %s", want, text)
		}
	}
}

func TestRewriteJSONModelPreservesUnknownMembers(t *testing.T) {
	raw := []byte(`{"id":"chatcmpl_1","model":"upstream-model","choices":[{"message":{"content":"hi"}}],"provider_private":{"keep":1}}`)
	out, err := RewriteJSONModel(raw, "public-model")
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(out, &object); err != nil {
		t.Fatal(err)
	}
	var model string
	if err := json.Unmarshal(object["model"], &model); err != nil || model != "public-model" {
		t.Fatalf("model = %q, err=%v, body=%s", model, err, out)
	}
	for _, key := range []string{"id", "choices", "provider_private"} {
		if _, ok := object[key]; !ok {
			t.Fatalf("rewrite dropped %q: %s", key, out)
		}
	}
}

func TestRewriteJSONModelSkipsRemarshalWhenUnchanged(t *testing.T) {
	raw := []byte(`{"id":"chatcmpl_1","model":"public-model","choices":[{"message":{"content":"hi"}}]}`)
	out, err := RewriteJSONModel(raw, "public-model")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(raw) {
		t.Fatalf("matching model must keep original bytes, got %s", out)
	}
}

func TestRewriteOpenAIChatBodySkipsRemarshalWhenUnchanged(t *testing.T) {
	raw := []byte(`{"model":"upstream","stream":true,"messages":[{"role":"user","content":"hi"}],"x_keep":1}`)
	out, err := RewriteOpenAIChatBody(raw, "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(raw) {
		t.Fatalf("no-op rewrite must keep original bytes, got %s", out)
	}
}

func TestRewriteOpenAIChatBodyNonStreamDropsStreamOptions(t *testing.T) {
	raw := []byte(`{"model":"client","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}],"x_keep":1}`)
	out, err := RewriteOpenAIChatBody(raw, "upstream", false)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if got, _ := body["stream"].(bool); got {
		t.Fatalf("stream=%v, want false", body["stream"])
	}
	if _, ok := body["stream_options"]; ok {
		t.Fatalf("stream_options survived a non-stream rewrite: %s", out)
	}
	if _, ok := body["x_keep"]; !ok {
		t.Fatalf("unknown member was dropped: %s", out)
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
