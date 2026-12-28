package gateway

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/executor"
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

func TestRelayNativeAnthropicStreamRestoresMultilineToolName(t *testing.T) {
	input := "event: content_block_start\n" +
		"data: {\"type\":\"content_block_start\",\"index\":0,\n" +
		"data: \"content_block\":{\"type\":\"tool_use\",\"id\":\"t1\",\"name\":\"foo_bar\",\"input\":{}}}\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), map[string]string{"foo_bar": "foo.bar"})
	if err != nil {
		t.Fatal(err)
	}
	if !stats.SawDone || stats.SSEEventCount != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	text := out.String()
	if !strings.Contains(text, `"name":"foo.bar"`) || strings.Contains(text, `"name":"foo_bar"`) {
		t.Fatalf("multiline tool name not restored: %s", text)
	}
	if !strings.Contains(text, "event: content_block_start") || !strings.Contains(text, "event: message_stop") {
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

func TestRelayNativeAnthropicStreamCollectsMultilineUsageAndStop(t *testing.T) {
	input := "event: message_start\n" +
		"data: {\"type\":\"message_start\",\n" +
		"data: \"message\":{\"id\":\"msg_1\",\"usage\":{\"input_tokens\":3,\"cache_read_input_tokens\":4}}}\n\n" +
		"event: message_delta\n" +
		"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\n" +
		"data: \"usage\":{\"output_tokens\":2}}\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != input {
		t.Fatalf("multiline native relay changed bytes:\n got %q\nwant %q", out.String(), input)
	}
	if derefInt(stats.PromptTokens) != 7 || derefInt(stats.CompletionTokens) != 2 {
		t.Fatalf("tokens = %d/%d, want 7/2", derefInt(stats.PromptTokens), derefInt(stats.CompletionTokens))
	}
	if stats.CacheReadTokens == nil || *stats.CacheReadTokens != 4 {
		t.Fatalf("cache read = %v", stats.CacheReadTokens)
	}
	if stats.FinishReason != "end_turn" || !stats.SawDone {
		t.Fatalf("finish=%q sawDone=%v", stats.FinishReason, stats.SawDone)
	}
}

func TestRelayNativeAnthropicStreamClassifiesMultilineError(t *testing.T) {
	input := "event: error\n" +
		"data: {\"type\":\"error\",\n" +
		"data: \"error\":{\"type\":\"rate_limit_error\",\"message\":\"slow down\"}}\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), nil)
	if err == nil {
		t.Fatal("expected multiline error frame to be classified")
	}
	if stats.FinishReason != "error" {
		t.Fatalf("finish reason = %q, want error", stats.FinishReason)
	}
	if out.String() != input {
		t.Fatalf("error frame must stay verbatim:\n got %q\nwant %q", out.String(), input)
	}
	var execErr *executor.ExecutionError
	if !errors.As(err, &execErr) || execErr.Classified.Kind != "rate_limit" {
		t.Fatalf("error = %v, want classified rate_limit", err)
	}
}

func TestRelayNativeAnthropicStreamErrorFrameIsCompleteAndTerminal(t *testing.T) {
	input := "event: error\n" +
		`data: {"type":"error","error":{"type":"overloaded_error","message":"try later"}}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), nil)
	if err == nil {
		t.Fatal("expected error frame to return a classified error")
	}
	if stats.FinishReason != "error" {
		t.Fatalf("finish reason = %q, want error", stats.FinishReason)
	}
	if out.String() != input {
		t.Fatalf("error frame must be relayed verbatim including its blank line:\n got %q\nwant %q", out.String(), input)
	}
	var execErr *executor.ExecutionError
	if !errors.As(err, &execErr) || execErr.Classified.Code == "" {
		t.Fatalf("error must be a classified ExecutionError, got %v", err)
	}
}

func TestRelayNativeAnthropicStreamClassifiesSpacedTypeErrorWithoutEventName(t *testing.T) {
	input := `data: {"type" : "error", "error": {"type": "rate_limit_error", "message": "slow down"}}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), nil)
	if err == nil {
		t.Fatal("expected spaced type:error frame to be classified as an error")
	}
	if stats.FinishReason != "error" {
		t.Fatalf("finish reason = %q, want error", stats.FinishReason)
	}
	if out.String() != input {
		t.Fatalf("error frame must be relayed verbatim:\n got %q\nwant %q", out.String(), input)
	}
	var execErr *executor.ExecutionError
	if !errors.As(err, &execErr) || execErr.Classified.Kind != "rate_limit" {
		t.Fatalf("error = %v, want classified rate_limit", err)
	}
}

func TestRelayNativeAnthropicStreamIncompleteWithoutMessageStop(t *testing.T) {
	input := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[]}}` + "\n\n" +
		"event: content_block_delta\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n"
	var out bytes.Buffer
	stats, err := relayNativeAnthropicStream(&out, strings.NewReader(input), nil)
	if err == nil {
		t.Fatal("expected incomplete stream error without message_stop")
	}
	var execErr *executor.ExecutionError
	if !errors.As(err, &execErr) || execErr.Classified.Code != "upstream_stream_incomplete" {
		t.Fatalf("error = %v, want upstream_stream_incomplete", err)
	}
	if stats.SawDone {
		t.Fatal("incomplete stream must not report SawDone")
	}
	if out.String() != input {
		t.Fatalf("partial frames must still be relayed verbatim:\n%s", out.String())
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
