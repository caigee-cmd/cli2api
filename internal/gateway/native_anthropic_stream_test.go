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
