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

func TestNativeAnthropicUsageAddsCachedShareToPrompt(t *testing.T) {
	raw := []byte(`{"id":"msg_1","type":"message","usage":{"input_tokens":10,"output_tokens":7,"cache_read_input_tokens":100,"cache_creation_input_tokens":5}}`)
	prompt, completion, cacheRead, cacheWrite, ok := nativeAnthropicUsage(raw)
	if !ok || prompt != 115 || completion != 7 {
		t.Fatalf("usage = %d/%d ok=%v", prompt, completion, ok)
	}
	if cacheRead == nil || *cacheRead != 100 || cacheWrite == nil || *cacheWrite != 5 {
		t.Fatalf("cache = %v/%v", cacheRead, cacheWrite)
	}
	if _, _, _, _, ok := nativeAnthropicUsage([]byte(`{"id":"msg_1"}`)); ok {
		t.Fatal("missing usage must report ok=false")
	}
}

func TestNativeChatUsageReadsProviderCacheAliases(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		cached int
	}{
		{"openai details", `{"usage":{"prompt_tokens":120,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":90}}}`, 90},
		{"deepseek qwen alias", `{"usage":{"prompt_tokens":120,"completion_tokens":8,"prompt_cache_hit_tokens":80}}`, 80},
		{"anthropic-style alias", `{"usage":{"prompt_tokens":120,"completion_tokens":8,"cache_read_input_tokens":70}}`, 70},
		{"input details", `{"usage":{"prompt_tokens":120,"completion_tokens":8,"input_tokens_details":{"cached_tokens":60}}}`, 60},
	} {
		prompt, completion, cached := nativeChatUsage([]byte(tc.body))
		if prompt == nil || *prompt != 120 || completion == nil || *completion != 8 {
			t.Fatalf("%s: tokens = %v/%v", tc.name, prompt, completion)
		}
		if cached == nil || *cached != tc.cached {
			t.Fatalf("%s: cached = %v, want %d", tc.name, cached, tc.cached)
		}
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
