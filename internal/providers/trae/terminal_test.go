package trae

import (
	"io"
	"strings"
	"testing"
)

type failingStream struct {
	data []byte
	err  error
}

func (f *failingStream) Read(p []byte) (int, error) {
	if len(f.data) > 0 {
		n := copy(p, f.data)
		f.data = f.data[n:]
		return n, nil
	}
	return 0, f.err
}

func (f *failingStream) Close() error { return nil }

// A transport read failure before Solo's `done` event must not be converted
// into a synthetic finish chunk plus [DONE]. Downstream used to stop at [DONE]
// and record the truncated turn as a success.
func TestRewriteSoloStreamDoesNotSynthesizeTerminalOnReadError(t *testing.T) {
	stream := "event: metadata\ndata: {\"model\":\"glm-5.2\"}\n\n" +
		"event: output\ndata: {\"response\":\"partial\"}\n\n"
	src := &failingStream{data: []byte(stream), err: io.ErrUnexpectedEOF}
	resp, err := rewriteSoloStream(src, "glm-5.2")
	if err != nil {
		t.Fatalf("headers should be exposed before the read error: %v", err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr == nil {
		t.Fatal("truncated stream was reported as complete")
	}
	text := string(body)
	if strings.Contains(text, "data: [DONE]") || strings.Contains(text, `"finish_reason":"stop"`) {
		t.Fatalf("failure was converted into a success terminal: %q", text)
	}
	if !strings.Contains(text, "partial") {
		t.Fatalf("content before the failure should stay relayed: %q", text)
	}
}

// A clean EOF without `done` keeps the existing salvage behavior: the upstream
// delivered a full body, so a synthesized terminal is a compatibility fallback,
// not a failure conversion.
func TestRewriteSoloStreamStillSalvagesCleanEOF(t *testing.T) {
	stream := "event: metadata\ndata: {\"model\":\"glm-5.2\"}\n\n" +
		"event: output\ndata: {\"response\":\"complete\"}\n\n"
	src := &failingStream{data: []byte(stream), err: io.EOF}
	resp, err := rewriteSoloStream(src, "glm-5.2")
	if err != nil {
		t.Fatalf("salvage path failed: %v", err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		t.Fatalf("clean EOF must not surface as an error: %v", readErr)
	}
	if !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("clean EOF salvage lost its terminal: %q", body)
	}
}
