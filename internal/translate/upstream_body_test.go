package translate

import (
	"encoding/json"
	"strings"
	"testing"
)

func decodeBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode body: %v (%s)", err, raw)
	}
	return body
}

func TestBuildOpenAIChatBodyOmitsInventedStreamOptions(t *testing.T) {
	req := ChatRequest{Model: "gpt-4o", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}
	raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "gpt-4o")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	if _, ok := body["stream_options"]; ok {
		t.Fatalf("pass-through must not invent stream_options: %s", raw)
	}
}

func TestBuildAnthropicBodyToolChoiceOmitInventsNothing(t *testing.T) {
	falseVal := false
	req := ChatRequest{
		Model:             "claude-sonnet-4",
		Messages:          []ChatMessage{{Role: "user", Content: "hi"}},
		Tools:             json.RawMessage(`[{"type":"function","function":{"name":"read","parameters":{"type":"object"}}}]`),
		ParallelToolCalls: &falseVal,
	}
	raw, err := BuildUpstreamBody(UpstreamAnthropic, req, "claude-sonnet-4")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	// Pass-through: omit tool_choice invents neither type:"auto" nor
	// disable_parallel_tool_use when the client only set parallel=false.
	if _, ok := body["tool_choice"]; ok {
		t.Fatalf("omit must not invent tool_choice: %#v", body["tool_choice"])
	}
	if _, ok := body["tools"]; !ok {
		t.Fatal("tools must still be forwarded")
	}
	req.ToolChoice = json.RawMessage(`"auto"`)
	raw, err = BuildUpstreamBody(UpstreamAnthropic, req, "claude-sonnet-4")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body = decodeBody(t, raw)
	choice, _ := body["tool_choice"].(map[string]any)
	if choice["type"] != "auto" || choice["disable_parallel_tool_use"] != true {
		t.Fatalf("explicit auto+parallel=false = %#v", choice)
	}
}

func TestBuildAnthropicBodyKeepsOnlyTemperature(t *testing.T) {
	req := ChatRequest{
		Model:       "claude-sonnet-4",
		Messages:    []ChatMessage{{Role: "user", Content: "hi"}},
		Temperature: json.RawMessage(`0.4`),
		TopP:        json.RawMessage(`0.9`),
	}
	raw, err := BuildUpstreamBody(UpstreamAnthropic, req, "claude-sonnet-4")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	if body["temperature"] != 0.4 {
		t.Fatalf("temperature missing: %s", raw)
	}
	if _, ok := body["top_p"]; ok {
		t.Fatalf("Anthropic must not send temperature and top_p together: %s", raw)
	}
}

func TestBuildAnthropicBodyKeepsTopPAlone(t *testing.T) {
	req := ChatRequest{
		Model:    "claude-sonnet-4",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		TopP:     json.RawMessage(`0.9`),
	}
	raw, err := BuildUpstreamBody(UpstreamAnthropic, req, "claude-sonnet-4")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	if body["top_p"] != 0.9 {
		t.Fatalf("top_p missing: %s", raw)
	}
}

func TestBuildAnthropicBodyForwardsTopKAndThinking(t *testing.T) {
	req := ChatRequest{
		Model:    "claude-sonnet-4",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		TopK:     json.RawMessage(`5`),
		Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":1024}`),
	}
	raw, err := BuildUpstreamBody(UpstreamAnthropic, req, "claude-sonnet-4")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	if body["top_k"] != float64(5) {
		t.Fatalf("top_k missing: %s", raw)
	}
	thinking, ok := body["thinking"].(map[string]any)
	if !ok || thinking["type"] != "enabled" || thinking["budget_tokens"] != float64(1024) {
		t.Fatalf("thinking missing: %s", raw)
	}
}

func TestBuildAnthropicBodyMapsChatFilePartToDocument(t *testing.T) {
	req := ChatRequest{
		Model: "claude-sonnet-4",
		Messages: []ChatMessage{{
			Role: "user",
			Content: []any{map[string]any{
				"type": "file",
				"file": map[string]any{"filename": "paper.pdf", "file_data": "data:application/pdf;base64,JVBERi0="},
			}},
		}},
	}
	raw, err := BuildUpstreamBody(UpstreamAnthropic, req, "claude-sonnet-4")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	messages, _ := body["messages"].([]any)
	message, _ := messages[0].(map[string]any)
	content, _ := message["content"].([]any)
	block, _ := content[0].(map[string]any)
	source, _ := block["source"].(map[string]any)
	if block["type"] != "document" || source["media_type"] != "application/pdf" || source["data"] != "JVBERi0=" {
		t.Fatalf("document block=%#v", block)
	}
}

func TestBuildOpenAIBodyDropsAnthropicTopK(t *testing.T) {
	req := ChatRequest{
		Model:    "gpt-4o",
		Messages: []ChatMessage{{Role: "user", Content: "hi"}},
		TopK:     json.RawMessage(`5`),
	}
	raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "gpt-4o")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	if _, ok := body["top_k"]; ok {
		t.Fatalf("OpenAI body must not carry Anthropic top_k: %s", raw)
	}
}

func TestBuildOpenAIChatBodyTypedSanitizeAndDeveloperRole(t *testing.T) {
	// Full tool round so normalize keeps the tool role (orphans flatten to user prose).
	req := ChatRequest{
		Model: "gpt-4o",
		Messages: []ChatMessage{
			{Role: "developer", Content: "rules"},
			{Role: "user", Content: "look"},
			{Role: "assistant", ToolCalls: json.RawMessage(`[{"id":"t1","type":"function","function":{"name":"shot","arguments":"{}"}}]`)},
			{
				Role:       "tool",
				ToolCallID: "t1",
				Content:    "caption",
				ToolResultImages: []any{
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
				},
				ToolResultIsError: true,
			},
		},
		IsReasoning:     boolPtr(true),
		EnableThinking:  boolPtr(true),
		ReasoningEffort: json.RawMessage(`"none"`),
		Temperature:     json.RawMessage(`null`),
	}
	raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "gpt-4o")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if strings.Contains(string(raw), "tool_result_images") || strings.Contains(string(raw), "tool_result_is_error") {
		t.Fatalf("gateway-only fields leaked: %s", raw)
	}
	if strings.Contains(string(raw), "is_reasoning") || strings.Contains(string(raw), "enable_thinking") {
		t.Fatalf("gateway switches leaked: %s", raw)
	}
	if strings.Contains(string(raw), "reasoning_effort") {
		t.Fatalf("none effort must be omitted: %s", raw)
	}
	body := decodeBody(t, raw)
	if _, ok := body["temperature"]; ok {
		t.Fatalf("null temperature must be omitted: %s", raw)
	}
	messages := body["messages"].([]any)
	first := messages[0].(map[string]any)
	if first["role"] != "system" {
		t.Fatalf("developer role was not rewritten: %#v", first["role"])
	}
	tool := messages[len(messages)-1].(map[string]any)
	parts, ok := tool["content"].([]any)
	if !ok || len(parts) < 2 {
		t.Fatalf("vision tool image must fold into content parts: %#v", tool["content"])
	}
}

func boolPtr(v bool) *bool { return &v }
