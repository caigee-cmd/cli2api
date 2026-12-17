package gateway

import (
	"bytes"
	"strings"
	"testing"
)

func TestAnthropicMessageResponseIncludesCacheUsage(t *testing.T) {
	resp := anthropicMessageResponse("req", "model", "ok", "", nil, "stop", 100, 20, ptrInt(64), ptrInt(12))
	usage, ok := resp["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage = %#v", resp["usage"])
	}
	if usage["cache_read_input_tokens"] != 64 {
		t.Fatalf("cache_read_input_tokens = %v", usage["cache_read_input_tokens"])
	}
	if usage["cache_creation_input_tokens"] != 12 {
		t.Fatalf("cache_creation_input_tokens = %v", usage["cache_creation_input_tokens"])
	}
	if usage["input_tokens"] != 24 {
		t.Fatalf("input_tokens = %v, want fresh input 24", usage["input_tokens"])
	}
}

func TestRelayAnthropicStreamIncludesCacheUsageInMessageDelta(t *testing.T) {
	body := strings.NewReader("data: {\"model\":\"m\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20,\"cache_read_input_tokens\":64,\"cache_creation_input_tokens\":12}}\n\ndata: [DONE]\n\n")
	var out bytes.Buffer
	stats, err := RelayAnthropicStream(&out, body, "req", "model")
	if err != nil {
		t.Fatal(err)
	}
	if stats.CacheReadTokens == nil || *stats.CacheReadTokens != 64 {
		t.Fatalf("cache read stats = %v", stats.CacheReadTokens)
	}
	if !strings.Contains(out.String(), `"cache_read_input_tokens":64`) {
		t.Fatalf("missing cache_read_input_tokens in stream: %s", out.String())
	}
	if !strings.Contains(out.String(), `"cache_creation_input_tokens":12`) {
		t.Fatalf("missing cache_creation_input_tokens in stream: %s", out.String())
	}
	if !strings.Contains(out.String(), `"input_tokens":24`) {
		t.Fatalf("missing fresh input_tokens in stream: %s", out.String())
	}
}

func TestRelayAnthropicStreamClosesTextBeforeLateThinking(t *testing.T) {
	body := strings.NewReader(
		"data: {\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"answer\"}}]}\n\n" +
			"data: {\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"late thought\"}}]}\n\n" +
			"data: {\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: [DONE]\n\n")
	var out bytes.Buffer
	if _, err := RelayAnthropicStream(&out, body, "req", "m"); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	stop := strings.Index(text, `"type":"content_block_stop"`)
	thinking := strings.Index(text, `"content_block":{"thinking"`)
	if stop < 0 || thinking < 0 || stop > thinking {
		t.Fatalf("text block must close before late thinking: %s", text)
	}
}

func TestAnthropicStopReasonMapsContentFilterToRefusal(t *testing.T) {
	if got := anthropicStopReason("content_filter", nil); got != "refusal" {
		t.Fatalf("content_filter stop reason = %q, want refusal", got)
	}
}

func TestAnthropicMessageResponseOmitsInventedEmptyTextAndStop(t *testing.T) {
	resp := anthropicMessageResponse("req", "model", "", "", nil, "", 0, 0, nil, nil)
	content, ok := resp["content"].([]any)
	if !ok {
		t.Fatalf("content = %#v", resp["content"])
	}
	if len(content) != 0 {
		t.Fatalf("pass-through must omit invented empty text block: %#v", content)
	}
	if resp["stop_reason"] != nil {
		t.Fatalf("pass-through must omit invented stop_reason: %#v", resp["stop_reason"])
	}
}

func TestShouldRectifyAnthropicRequest(t *testing.T) {
	for _, model := range []string{"codex/gpt-5", "kiro/claude", "meta/llama", "muse/llama"} {
		raw := []byte(`{"model":"` + model + `"}`)
		if shouldRectifyAnthropicRequest(raw) {
			t.Fatalf("%s must preserve encrypted reasoning envelopes", model)
		}
	}
	for _, model := range []string{"glm-5.2", "qoder/glm-5.2", ""} {
		raw := []byte(`{"model":"` + model + `"}`)
		if !shouldRectifyAnthropicRequest(raw) {
			t.Fatalf("%s should use the legacy rectifier", model)
		}
	}
}
