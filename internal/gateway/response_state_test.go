package gateway

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResponsesStateCaptureKeepsTerminalOutputAcrossWrites(t *testing.T) {
	const created = "event: response.created\r\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"output\":[]}}\r\n\r\n"
	const trailing = "data: {\"type\":\"response.in_progress\",\"response\":{\"id\":\"resp_1\",\"output\":[]}}\n\n"
	for _, terminal := range []string{"response.completed", "response.incomplete"} {
		t.Run(terminal, func(t *testing.T) {
			frame := "data: {\"type\":\"" + terminal + "\",\r\ndata: \"response\":{\"id\":\"resp_1\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\"}]}}\r\n\r\n"
			input := created + frame + trailing
			rec := httptest.NewRecorder()
			capture := newResponseStateCaptureWriter(rec)
			for i := 0; i < len(input); i++ {
				if _, err := capture.Write([]byte(input[i : i+1])); err != nil {
					t.Fatal(err)
				}
			}
			id, output, err := capture.Result()
			if err != nil || id != "resp_1" || len(output) != 1 || !strings.Contains(string(output[0]), `"role":"assistant"`) {
				t.Fatalf("captured id=%q output=%s error=%v", id, output, err)
			}
			if rec.Body.String() != input {
				t.Fatal("capture changed the relayed bytes")
			}
		})
	}
}

func TestResponsesStateCaptureRequiresTerminalResponse(t *testing.T) {
	capture := newResponseStateCaptureWriter(httptest.NewRecorder())
	capture.observe([]byte("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n"))
	id, _, err := capture.Result()
	var httpErr *chatHTTPError
	if id != "" || !errors.As(err, &httpErr) || httpErr.Code != "response_state_missing_terminal" {
		t.Fatalf("captured id=%q error=%v", id, err)
	}
}

func TestResponsesStateCaptureBoundsPartialLines(t *testing.T) {
	capture := newResponseStateCaptureWriter(httptest.NewRecorder())
	capture.observe([]byte("event: response.completed\ndata: "))
	capture.observe([]byte(strings.Repeat("x", maxResponseStateCaptureBytes)))
	_, _, err := capture.Result()
	var httpErr *chatHTTPError
	if !errors.As(err, &httpErr) || httpErr.Code != "response_state_too_large" {
		t.Fatalf("capture error=%v, want response_state_too_large", err)
	}
	if capture.partialLine != nil || capture.lines != nil {
		t.Fatal("capture kept the oversized frame in memory")
	}
}
