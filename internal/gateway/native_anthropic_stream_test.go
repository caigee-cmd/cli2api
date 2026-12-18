package gateway

import (
	"bytes"
	"strings"
	"testing"
)

func TestRelayNativeAnthropicStreamRestoresToolName(t *testing.T) {
	input := "event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"foo_bar","input":{}}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), map[string]string{"foo_bar": "foo.bar"})
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	if !stats.SawDone || stats.SSEEventCount != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	text := out.String()
	if !strings.Contains(text, `"name":"foo.bar"`) {
		t.Fatalf("tool name not restored: %s", text)
	}
	if !strings.Contains(text, "event: message_stop") {
		t.Fatalf("event framing lost: %s", text)
	}
}

func TestRelayNativeAnthropicStreamKeepsUnrelatedFramesVerbatim(t *testing.T) {
	// Content deltas must stay byte-for-byte even when a tool-name map is
	// present: decode/remarsal only runs when a sanitized name appears.
	delta := `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`
	input := "event: content_block_delta\n" + delta + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), map[string]string{"foo_bar": "foo.bar"})
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	if !stats.SawDone || stats.SSEEventCount != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	if !strings.Contains(out.String(), delta) {
		t.Fatalf("unrelated frame must stay verbatim: %s", out.String())
	}
}

func TestRelayNativeAnthropicStreamCollectsUsageAndStop(t *testing.T) {
	input := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":10,"cache_creation_input_tokens":5,"cache_read_input_tokens":100,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), nil)
	if err != nil {
		t.Fatalf("relay: %v", err)
	}
	if out.String() != input {
		t.Fatalf("native relay must stay byte-for-byte:\n%s", out.String())
	}
	if derefInt(stats.PromptTokens) != 115 || derefInt(stats.CompletionTokens) != 7 {
		t.Fatalf("tokens = %d/%d, want 115/7", derefInt(stats.PromptTokens), derefInt(stats.CompletionTokens))
	}
	if stats.CacheReadTokens == nil || *stats.CacheReadTokens != 100 {
		t.Fatalf("cache read = %v", stats.CacheReadTokens)
	}
	if stats.CacheWriteTokens == nil || *stats.CacheWriteTokens != 5 {
		t.Fatalf("cache write = %v", stats.CacheWriteTokens)
	}
	if stats.FinishReason != "end_turn" || !stats.SawDone {
		t.Fatalf("finish=%q sawDone=%v", stats.FinishReason, stats.SawDone)
	}
	if stats.FirstTokenAt == nil {
		t.Fatal("first token timestamp missing")
	}
	if stats.UsageSource != "upstream" {
		t.Fatalf("usage source = %q", stats.UsageSource)
	}
}

func TestRestoreAnthropicEventNamesReportsChange(t *testing.T) {
	event := map[string]any{
		"type": "content_block_start",
		"content_block": map[string]any{
			"type": "tool_use", "name": "foo_bar",
		},
	}
	if !restoreAnthropicEventNames(event, map[string]string{"foo_bar": "foo.bar"}) {
		t.Fatal("expected changed=true when name remapped")
	}
	block := event["content_block"].(map[string]any)
	if block["name"] != "foo.bar" {
		t.Fatalf("name=%v", block["name"])
	}
	if restoreAnthropicEventNames(event, map[string]string{"foo_bar": "foo.bar"}) {
		t.Fatal("already-restored name must report changed=false")
	}
}
