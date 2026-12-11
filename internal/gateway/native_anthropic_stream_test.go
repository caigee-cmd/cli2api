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
