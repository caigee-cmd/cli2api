package qoder

import (
	"strings"
	"testing"
)

func TestUnwrapCosyBytesNestedStringBody(t *testing.T) {
	raw := []byte(`{"body":"{\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}"}`)
	got := unwrapCosyBytes(raw)
	if !strings.Contains(string(got), `"content":"hi"`) {
		t.Fatalf("unwrap = %s", got)
	}
}

func TestWalkUpstreamCosyContentDelta(t *testing.T) {
	src := strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"b\"},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n")
	var content strings.Builder
	var finish string
	err := walkUpstreamCosy(src, func(p cosyPayload) error {
		frame := frameFromCosy(p, nil)
		content.WriteString(frame.content)
		if frame.finish != "" {
			finish = frame.finish
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if content.String() != "ab" || finish != "stop" {
		t.Fatalf("content=%q finish=%q", content.String(), finish)
	}
}

func TestFrameFromCosyBusyEnvelope(t *testing.T) {
	// Top-level gateway code plus a nested message that still carries 10605.
	p, ok := decodeCosyPayload(`{"code":"403","message":"{\"code\":\"10605\",\"retryAfterSeconds\":3,\"message\":\"queued\"}"}`)
	if !ok {
		t.Fatal("decode failed")
	}
	frame := frameFromCosy(p, nil)
	if frame.busyCode == "" || frame.errText == "" {
		t.Fatalf("busy frame missing: %+v", frame)
	}
}
