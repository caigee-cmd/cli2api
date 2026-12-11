package translate

import (
	"encoding/json"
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

func TestBuildOpenAIChatBodyAsksForStreamUsage(t *testing.T) {
	req := ChatRequest{Model: "gpt-4o", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}
	raw, err := BuildUpstreamBody(UpstreamOpenAI, req, "gpt-4o")
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	body := decodeBody(t, raw)
	options, ok := body["stream_options"].(map[string]any)
	if !ok || options["include_usage"] != true {
		t.Fatalf("stream_options must request usage: %s", raw)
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
