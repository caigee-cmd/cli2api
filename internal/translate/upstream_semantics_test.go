package translate

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// These tests assert semantic invariants that upstream APIs enforce before the
// model sees a request. They intentionally use malformed or incomplete
// conversation shapes that real agent clients produce after a failed tool
// round, a stopped stream or a retry.
func TestUpstreamBodySemanticInvariants(t *testing.T) {
	t.Run("anthropic leading assistant becomes user", func(t *testing.T) {
		raw, err := BuildUpstreamBody(UpstreamAnthropic, ChatRequest{
			Model: "m", Messages: []ChatMessage{{Role: "assistant", Content: "answer"}},
		}, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		messages, _ := body["messages"].([]any)
		if len(messages) < 2 {
			t.Fatalf("want synthetic user + assistant, got %s", raw)
		}
		first, _ := messages[0].(map[string]any)
		if first["role"] != "user" {
			t.Fatalf("first role = %v, want user: %s", first["role"], raw)
		}
		second, _ := messages[1].(map[string]any)
		if second["role"] != "assistant" {
			t.Fatalf("second role = %v, want assistant: %s", second["role"], raw)
		}
	})

	t.Run("empty messages rejected", func(t *testing.T) {
		_, err := BuildUpstreamBody(UpstreamAnthropic, ChatRequest{
			Model: "m", Messages: []ChatMessage{{Role: "system", Content: "sys"}},
		}, "m")
		if err == nil {
			t.Fatal("system-only request built an empty Anthropic messages array")
		}
	})

	t.Run("complete tool round survives", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","type":"function","function":{"name":"inspect","arguments":"{}"}}]`)},
			{Role: "tool", ToolCallID: "t1", Name: "inspect", Content: "done"},
			{Role: "user", Content: "next"},
		}}
		raw, err := BuildUpstreamBody(UpstreamAnthropic, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		messages, _ := body["messages"].([]any)
		var sawToolUse, sawToolResult bool
		for _, item := range messages {
			message, _ := item.(map[string]any)
			content, _ := message["content"].([]any)
			for _, rawBlock := range content {
				block, _ := rawBlock.(map[string]any)
				if block["type"] == "tool_use" && block["id"] == "t1" {
					sawToolUse = true
				}
				if block["type"] == "tool_result" && block["tool_use_id"] == "t1" {
					sawToolResult = true
				}
			}
		}
		if !sawToolUse || !sawToolResult {
			t.Fatalf("complete tool round was altered: %s", raw)
		}
	})

	t.Run("orphan tool result is not sent as tool role", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "tool", ToolCallID: "missing", Name: "inspect", Content: "old output"},
			{Role: "user", Content: "continue"},
		}}
		raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		messages, _ := body["messages"].([]any)
		for _, item := range messages {
			message, _ := item.(map[string]any)
			if message["role"] == "tool" {
				t.Fatalf("orphan tool result stayed a tool role: %s", raw)
			}
		}
	})

	t.Run("incomplete tool round stubs missing results and keeps tool_calls", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "user", Content: "run two"},
			{Role: "assistant", Content: "calling", ToolCalls: json.RawMessage(`[{"id":"t1","type":"function","function":{"name":"one","arguments":"{}"}},{"id":"t2","type":"function","function":{"name":"two","arguments":"{}"}}]`)},
			{Role: "tool", ToolCallID: "t1", Name: "one", Content: "first"},
			{Role: "user", Content: "where is second?"},
		}}
		raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		messages, _ := body["messages"].([]any)
		var sawAssistantCalls bool
		toolIDs := map[string]string{}
		for _, item := range messages {
			message, _ := item.(map[string]any)
			switch message["role"] {
			case "assistant":
				calls, _ := message["tool_calls"].([]any)
				if len(calls) != 2 {
					t.Fatalf("incomplete round must keep tool_calls: %s", raw)
				}
				sawAssistantCalls = true
			case "tool":
				id, _ := message["tool_call_id"].(string)
				content, _ := message["content"].(string)
				toolIDs[id] = content
			case "user":
				content, _ := message["content"].(string)
				if strings.Contains(content, "[tool result") {
					t.Fatalf("incomplete round must not flatten to user prose: %s", raw)
				}
			}
		}
		if !sawAssistantCalls {
			t.Fatalf("assistant tool_calls missing: %s", raw)
		}
		if toolIDs["t1"] != "first" {
			t.Fatalf("existing tool result lost: %v in %s", toolIDs, raw)
		}
		if _, ok := toolIDs["t2"]; !ok {
			t.Fatalf("missing tool result was not stubbed: %v in %s", toolIDs, raw)
		}
	})

	t.Run("anthropic tool result precedes same-turn text", func(t *testing.T) {
		chat, err := TranslateAnthropicMessages(AnthropicMessagesRequest{
			Model: "m",
			Messages: []AnthropicMessage{
				{Role: "user", Content: json.RawMessage(`"run"`)},
				{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"t1","name":"inspect","input":{}}]`)},
				{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"next"},{"type":"tool_result","tool_use_id":"t1","content":"done"}]`)},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var roles []string
		for _, message := range chat.Messages {
			roles = append(roles, message.Role)
		}
		if len(roles) != 4 || roles[0] != "user" || roles[1] != "assistant" || roles[2] != "tool" || roles[3] != "user" {
			t.Fatalf("roles = %v, want [user assistant tool user]", roles)
		}
		raw, err := BuildUpstreamBody(UpstreamOpenAI, chat, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		messages, _ := body["messages"].([]any)
		if len(messages) < 4 {
			t.Fatalf("tool round lost in OpenAI body: %s", raw)
		}
		assistant, _ := messages[1].(map[string]any)
		if calls, ok := assistant["tool_calls"].([]any); !ok || len(calls) != 1 {
			t.Fatalf("assistant tool_calls missing: %s", raw)
		}
		if tool, _ := messages[2].(map[string]any); tool["role"] != "tool" {
			t.Fatalf("tool result not immediately after assistant: %s", raw)
		}
	})

	t.Run("malformed tool call is canonicalized", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","function":{"name":"inspect","arguments":"not-json"}}]`)},
			{Role: "tool", ToolCallID: "t1", Content: "done"},
		}}
		raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		messages, _ := body["messages"].([]any)
		assistant, _ := messages[1].(map[string]any)
		calls, _ := assistant["tool_calls"].([]any)
		call, _ := calls[0].(map[string]any)
		if call["type"] != "function" {
			t.Fatalf("tool call type missing: %s", raw)
		}
		function, _ := call["function"].(map[string]any)
		if function["arguments"] != "{}" {
			t.Fatalf("invalid arguments not repaired: %s", raw)
		}
	})

	t.Run("empty tool name is dropped not invented", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","function":{"name":"","arguments":"{}"}},{"id":"t2","function":{"name":"inspect","arguments":"{}"}}]`)},
			{Role: "tool", ToolCallID: "t2", Content: "done"},
		}}
		raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		messages, _ := body["messages"].([]any)
		assistant, _ := messages[1].(map[string]any)
		calls, _ := assistant["tool_calls"].([]any)
		if len(calls) != 1 {
			t.Fatalf("want one named tool_call, got %s", raw)
		}
		function, _ := calls[0].(map[string]any)["function"].(map[string]any)
		if function["name"] != "inspect" {
			t.Fatalf("empty name must be dropped, not invented as tool: %s", raw)
		}
		if strings.Contains(string(raw), `"name":"tool"`) {
			t.Fatalf("must not invent name tool: %s", raw)
		}

		anthropic, err := BuildUpstreamBody(UpstreamAnthropic, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(anthropic), `"name":"tool"`) {
			t.Fatalf("anthropic must not invent name tool: %s", anthropic)
		}
		if !strings.Contains(string(anthropic), `"name":"inspect"`) {
			t.Fatalf("anthropic must keep named tool_use: %s", anthropic)
		}
	})

	t.Run("empty tool result id is dropped not invented", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t2","function":{"name":"inspect","arguments":"{}"}}]`)},
			{Role: "tool", Content: "orphan-no-id"},
			{Role: "tool", ToolCallID: "t2", Content: "done"},
		}}
		anthropic, err := BuildUpstreamBody(UpstreamAnthropic, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(anthropic), `"tool_use_id":"tool"`) || strings.Contains(string(anthropic), "orphan-no-id") {
			t.Fatalf("must drop id-less tool_result, not invent id tool: %s", anthropic)
		}
		if !strings.Contains(string(anthropic), `"tool_use_id":"t2"`) {
			t.Fatalf("named tool_result must survive: %s", anthropic)
		}

		responses, err := BuildUpstreamBody(UpstreamResponses, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(responses), `"call_id":"tool"`) || strings.Contains(string(responses), "orphan-no-id") {
			t.Fatalf("must drop id-less function_call_output, not invent call_id tool: %s", responses)
		}
		if !strings.Contains(string(responses), `"call_id":"t2"`) {
			t.Fatalf("named function_call_output must survive: %s", responses)
		}
	})

	t.Run("reasoning only assistant survives", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "user", Content: "think"},
			{Role: "assistant", ReasoningContent: "hidden plan"},
		}}
		raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "hidden plan") {
			t.Fatalf("reasoning-only assistant was dropped: %s", raw)
		}
	})

	t.Run("openai body strips gateway-only tool fields", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","type":"function","function":{"name":"inspect","arguments":"{}"}}]`)},
			{Role: "tool", ToolCallID: "t1", Content: "done", ToolResultIsError: true, ToolResultImages: []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}}}},
		}}
		raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "tool_result_is_error") || strings.Contains(string(raw), "tool_result_images") {
			t.Fatalf("gateway-only fields leaked upstream: %s", raw)
		}
		if !strings.Contains(string(raw), "https://example.com/a.png") {
			t.Fatalf("tool image URL was silently dropped: %s", raw)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		foundVision := false
		for _, item := range body["messages"].([]any) {
			message, _ := item.(map[string]any)
			if message["role"] != "tool" {
				continue
			}
			parts, _ := message["content"].([]any)
			for _, rawPart := range parts {
				part, _ := rawPart.(map[string]any)
				if part["type"] == "image_url" {
					foundVision = true
				}
			}
		}
		if !foundVision {
			t.Fatalf("http tool image must stay an image_url part for vision: %s", raw)
		}
	})

	t.Run("responses orphan output has no function_call_output", func(t *testing.T) {
		req := ChatRequest{Model: "m", Messages: []ChatMessage{
			{Role: "tool", ToolCallID: "missing", Content: "old"},
			{Role: "user", Content: "go"},
		}}
		raw, err := BuildUpstreamBody(UpstreamResponses, req, "m")
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		input, _ := body["input"].([]any)
		for _, item := range input {
			entry, _ := item.(map[string]any)
			if entry["type"] == "function_call_output" {
				t.Fatalf("orphan function_call_output survived: %s", raw)
			}
		}
	})
}

func TestNormalizeChatMessagesIsIdempotent(t *testing.T) {
	cases := map[string][]ChatMessage{
		"complete round": {
			{Role: "user", Content: "run"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","type":"function","function":{"name":"inspect","arguments":"{}"}}]`)},
			{Role: "tool", ToolCallID: "t1", Content: "done"},
		},
		"orphan result": {
			{Role: "tool", ToolCallID: "missing", Content: "old"},
			{Role: "user", Content: "go"},
		},
		"incomplete round": {
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","type":"function","function":{"name":"inspect","arguments":"{}"}},{"id":"t2","type":"function","function":{"name":"other","arguments":"{}"}}]`)},
			{Role: "tool", ToolCallID: "t1", Content: "done"},
			{Role: "user", Content: "go"},
		},
		"empty assistant": {
			{Role: "user", Content: "hi"},
			{Role: "assistant", Content: ""},
			{Role: "assistant", Content: "   "},
		},
	}
	for name, messages := range cases {
		once := NormalizeChatMessages(messages)
		twice := NormalizeChatMessages(once)
		if !reflect.DeepEqual(once, twice) {
			t.Fatalf("%s: normalization is not idempotent:\nonce=%+v\ntwice=%+v", name, once, twice)
		}
	}
}
