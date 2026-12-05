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
