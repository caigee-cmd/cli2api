package translate

import "testing"

func TestParseResponsesEventCanonicalUsage(t *testing.T) {
	payload := `{"type":"response.completed","response":{"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":64,"cache_write_tokens":12},"output_tokens_details":{"reasoning_tokens":7}}}}`
	event, ok := ParseResponsesEvent(payload)
	if !ok || !event.Terminal {
		t.Fatalf("event=%+v ok=%v", event, ok)
	}
	// Pass-through: completed is terminal; omit invented finish_reason "stop".
	if event.FinishReason != "" {
		t.Fatalf("must not invent finish_reason: %q", event.FinishReason)
	}
	if event.CachedTokens == nil || *event.CachedTokens != 64 {
		t.Fatalf("cached tokens=%v", event.CachedTokens)
	}
	if event.CacheWriteTokens == nil || *event.CacheWriteTokens != 12 {
		t.Fatalf("cache write tokens=%v", event.CacheWriteTokens)
	}
	if event.ReasoningTokens == nil || *event.ReasoningTokens != 7 {
		t.Fatalf("reasoning tokens=%v", event.ReasoningTokens)
	}
}

func TestParseResponsesEventIncompleteAndFailedReasons(t *testing.T) {
	// Intentional semantic map: response.incomplete → finish_reason "length"
	// (not invent-on-omit; matches Chat Completions truncation).
	incomplete, ok := ParseResponsesEvent(`{"type":"response.incomplete","response":{"status":"incomplete"}}`)
	if !ok || !incomplete.Terminal || incomplete.FinishReason != "length" {
		t.Fatalf("incomplete=%+v ok=%v", incomplete, ok)
	}
	failed, ok := ParseResponsesEvent(`{"type":"response.failed","response":{"status":"failed"}}`)
	if !ok || !failed.Terminal || failed.FinishReason != "error" {
		t.Fatalf("failed=%+v ok=%v", failed, ok)
	}
}
