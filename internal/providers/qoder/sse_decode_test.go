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

func TestUnwrapCosyBytesNonObjectBodyFallsBackToEnvelope(t *testing.T) {
	// A body string that is not a JSON object must not hide the envelope's own
	// code/message: the busy classification lives on the outer frame.
	raw := []byte(`{"body":"not json","code":"403","message":"{\"code\":\"10605\",\"retryAfterSeconds\":3,\"message\":\"queued\"}"}`)
	if got := string(unwrapCosyBytes(raw)); got != string(raw) {
		t.Fatalf("unwrap = %s", got)
	}
	p, ok := decodeCosyPayload(string(raw))
	if !ok {
		t.Fatal("envelope must still decode")
	}
	frame := frameFromCosy(p, nil)
	if frame.errText == "" || frame.busyCode == "" {
		t.Fatalf("envelope busy classification lost: %+v", frame)
	}
	for _, body := range []string{`""`, `"[1,2]"`, `"42"`, `"null"`} {
		raw := []byte(`{"body":` + body + `,"code":"10605","message":"queued"}`)
		if got := string(unwrapCosyBytes(raw)); got != string(raw) {
			t.Fatalf("body=%s unwrap=%s", body, got)
		}
	}
}

func TestDecodeCosyPayloadShapes(t *testing.T) {
	cases := []struct {
		name        string
		data        string
		wantOK      bool
		wantContent string
		wantFinish  string
		wantCode    string
	}{
		{"bare", `{"choices":[{"delta":{"content":"a"},"finish_reason":"stop"}]}`, true, "a", "stop", ""},
		{"object-body", `{"body":{"choices":[{"delta":{"content":"a"},"finish_reason":"stop"}]}}`, true, "a", "stop", ""},
		{"string-body", `{"body":"{\"choices\":[{\"delta\":{\"content\":\"a\"},\"finish_reason\":\"stop\"}]}"}`, true, "a", "stop", ""},
		{"null-body-keeps-envelope", `{"body":null,"code":"403","message":"queued"}`, true, "", "", "403"},
		{"empty-string-body-keeps-envelope", `{"body":"","code":"403"}`, true, "", "", "403"},
		{"non-object-string-body-keeps-envelope", `{"body":"plain","code":"403"}`, true, "", "", "403"},
		{"object-body-wins-over-envelope", `{"body":{"choices":[{"delta":{"content":"a"}}]},"code":"403"}`, true, "a", "", ""},
		{"heartbeat", `{"body":{"choices":[{"delta":{},"finish_reason":null}]}}`, true, "", "", ""},
		{"broken", `{"body":`, false, "", "", ""},
		{"scalar", `42`, false, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, ok := decodeCosyPayload(tc.data)
			if ok != tc.wantOK {
				t.Fatalf("ok=%v want=%v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			frame := frameFromCosy(payload, nil)
			if frame.content != tc.wantContent || frame.finish != tc.wantFinish {
				t.Fatalf("content=%q finish=%q", frame.content, frame.finish)
			}
			if got := codeString(payload.Code); got != tc.wantCode {
				t.Fatalf("code=%q want=%q", got, tc.wantCode)
			}
		})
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
