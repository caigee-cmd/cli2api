package qoder

import (
	"bytes"
	"strings"
	"testing"
)

// A buffered (non-stream) turn that produced content and then received an
// upstream error frame is a failed turn, not a successful partial answer.
func TestOutcomeFromUpstreamSSEFailsOnLateErrorFrame(t *testing.T) {
	raw := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"partial"}}]}`,
		`data: {"error":{"type":"invalid_request_error","message":"context window exceeded"}}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"
	_, err := outcomeFromUpstreamSSE("glm-5.2", []byte(raw))
	if err == nil || !strings.Contains(err.Error(), "context window exceeded") {
		t.Fatalf("late error frame was ignored: %v", err)
	}
}

func TestOutcomeFromUpstreamSSEKeepsSuccessfulTurn(t *testing.T) {
	raw := `data: {"choices":[{"delta":{"content":"hello"}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n" + "data: [DONE]\n\n"
	out, err := outcomeFromUpstreamSSE("glm-5.2", []byte(raw))
	if err != nil || out.Content != "hello" || out.FinishReason != "stop" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
}

// A frame that carries both tool-convertible content and an error must still
// terminate as an error; the converter must not emit a normal [DONE].
func TestWriteOpenAIChunksToolFrameWithErrorStaysFailed(t *testing.T) {
	raw := `data: {"choices":[{"delta":{"content":"partial","tool_calls":[{"index":0,"id":"call_1","function":{"name":"lookup","arguments":"{}"}}]}}],"error":{"message":"boom","type":"api_error"}}` + "\n\n" +
		`data: [DONE]` + "\n\n"
	var out bytes.Buffer
	if err := writeOpenAIChunks(&out, strings.NewReader(raw), "glm-5.2"); err != nil {
		t.Fatalf("rewrite failed: %v", err)
	}
	if strings.Contains(out.String(), "[DONE]") {
		t.Fatalf("success terminator followed a same-frame error: %q", out.String())
	}
	if !strings.Contains(out.String(), "boom") {
		t.Fatalf("error frame missing: %q", out.String())
	}
}

// terminal error frame.
func TestWriteOpenAIChunksStopsAfterErrorFrame(t *testing.T) {
	raw := `data: {"choices":[{"delta":{"content":"partial"}}]}` + "\n\n" +
		`data: {"error":{"message":"boom","type":"api_error"}}` + "\n\n" +
		`data: [DONE]` + "\n\n"
	var out bytes.Buffer
	if err := writeOpenAIChunks(&out, strings.NewReader(raw), "glm-5.2"); err != nil {
		t.Fatalf("rewrite failed: %v", err)
	}
	if strings.Contains(out.String(), "[DONE]") {
		t.Fatalf("success terminator followed an error frame: %q", out.String())
	}
	if !strings.Contains(out.String(), "boom") {
		t.Fatalf("error frame missing: %q", out.String())
	}
}
