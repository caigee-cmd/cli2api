package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

func nativeDeliveryRequest(t *testing.T, tools string, choice string, parallel *bool) toolcall.Request {
	t.Helper()
	var choiceRaw json.RawMessage
	if choice != "" {
		choiceRaw = json.RawMessage(choice)
	}
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, json.RawMessage(tools), choiceRaw, parallel, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func nativeDeliveryStream(frames ...string) string {
	return strings.Join(frames, "\n")
}

func assertNativeDeliveryFailure(t *testing.T, upstream string, request toolcall.Request, forbidden ...string) {
	t.Helper()
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request)
	if err == nil {
		t.Fatal("native tool delivery should have been rejected")
	}
	if stats.DownstreamTerminal != "error" || stats.FinishReason != "error" {
		t.Fatalf("stats = %+v", stats)
	}
	got := out.String()
	if strings.Contains(got, "response.completed") {
		t.Fatalf("rejected turn wrote response.completed: %s", got)
	}
	for _, value := range forbidden {
		if strings.Contains(got, value) {
			t.Fatalf("rejected turn leaked %q: %s", value, got)
		}
	}
	if strings.Count(got, "event: error") != 1 {
		t.Fatalf("expected exactly one structured error, got %d: %s", strings.Count(got, "event: error"), got)
	}
}

func TestNativeDeliveryRejectsVisibleCallOmittedByTerminal(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"describe","parameters":{"type":"object"}},{"type":"function","name":"lookup","parameters":{"type":"object"}}]`,
		`{"type":"function","name":"lookup"}`, nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_describe","type":"function_call","call_id":"call_describe","name":"describe","arguments":"{}"}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_lookup","type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_lookup","type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.output_item.done", "function_call", "response.completed")
}

func TestNativeDeliveryRejectsParallelCallsBeyondTerminal(t *testing.T) {
	parallel := false
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`,
		"", &parallel)
	upstream := nativeDeliveryStream(
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}}`,
		``,
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_2","type":"function_call","call_id":"call_2","name":"lookup","arguments":"{}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.output_item.done", "function_call", "response.completed")
}

func TestNativeDeliveryRejectsEarlierInvalidCompleteFrameRepairedByTerminal(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}]`,
		"", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"ok\""}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"ok\"}"}]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.output_item.done", "function_call", "response.completed")
}

func TestNativeDeliveryRejectsToolInsideControlFrame(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":"}]}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.created", "function_call", "response.completed")
}

func TestNativeDeliveryRejectsSSEEventTypeConflict(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.output_item", "function_call", "response.completed")
}

func TestNativeDeliveryRejectsMalformedArgumentFrame(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","call_id":"call_1","delta":"{\"q\":\"ok\"}"}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","call_id":"call_1","delta":"{\"q":`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"ok\"}"}]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "function_call", `"q"`, "response.completed")
}

func TestNativeDeliveryRejectsToolEmbeddedInNestedControlOutput(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"msg_1","type":"message"},"response":{"id":"resp_1","status":"in_progress","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.output_item.added", "function_call", "response.completed")
}

func TestNativeDeliveryAcceptsCustomCompletionWithNonEmptyInput(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"custom","name":"exec"}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"ct_1","type":"custom_tool_call","call_id":"call_1","name":"exec","input":""}}`,
		``,
		`event: response.custom_tool_call_input.done`,
		`data: {"type":"response.custom_tool_call_input.done","item_id":"ct_1","input":"pwd"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"ct_1","type":"custom_tool_call","call_id":"call_1","name":"exec","input":"pwd"}]}}`,
		``,
	)
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "response.custom_tool_call_input.done") || !strings.Contains(out.String(), `"input":"pwd"`) {
		t.Fatalf("legal non-empty custom completion was not delivered: %s", out.String())
	}
}

func TestNativeDeliveryAcceptsDataOnlySSE(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"type":"response.output_text.delta","delta":"hello"}`,
		``,
		`data: {"type":"response.completed","response":{"status":"completed","output":[]}}`,
		``,
	}, "\n")
	var out bytes.Buffer
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil)
	if err != nil {
		t.Fatal(err)
	}
	if stats.FinishReason != "stop" || stats.DownstreamTerminal != "done" {
		t.Fatalf("data-only terminal stats = %+v", stats)
	}
	if !strings.Contains(out.String(), "hello") || !strings.Contains(out.String(), "response.completed") {
		t.Fatalf("data-only SSE was not delivered: %s", out.String())
	}
}

func TestNativeDeliveryRejectsCompletedEventWithTruncatedBody(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"incomplete","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.output_item.done", "function_call", "response.completed")
}

// clientSSEFrame is an independent parser used by tests. It only accepts a
// frame when a blank line terminates it, so a missing trailing blank line is
// not silently treated as a complete client event.
type clientSSEFrame struct {
	Event string
	Data  string
}

func parseClientSSE(raw string) []clientSSEFrame {
	var frames []clientSSEFrame
	var lines []string
	flush := func() {
		if len(lines) == 0 {
			return
		}
		var frame clientSSEFrame
		var data []string
		for _, line := range lines {
			line = strings.TrimSuffix(line, "\r")
			switch {
			case strings.HasPrefix(line, "event:"):
				frame.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		frame.Data = strings.Join(data, "\n")
		if frame.Event != "" || frame.Data != "" {
			frames = append(frames, frame)
		}
		lines = nil
	}
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		lines = append(lines, line)
	}
	return frames
}

func TestNativeFailureWritesOneCompleteSSEEvent(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		tail string
	}{
		{"failed", "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"secret upstream\"}}}\n\n", "response.failed"},
		{"error", "event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"secret upstream\"}}\n\n", "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			stats, err := RelayNativeResponsesStream(&out, strings.NewReader(tc.body), nil)
			if err == nil {
				t.Fatal("upstream failure must return an error")
			}
			if stats.DownstreamTerminal != "error" || stats.FinishReason != "error" {
				t.Fatalf("stats = %+v", stats)
			}
			frames := parseClientSSE(out.String())
			if len(frames) != 1 {
				t.Fatalf("client received %d complete frames, want 1: %q", len(frames), out.String())
			}
			if frames[0].Event != tc.tail {
				t.Fatalf("event = %q, want %q", frames[0].Event, tc.tail)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(frames[0].Data), &payload); err != nil {
				t.Fatalf("client error payload is not JSON: %v (%q)", err, frames[0].Data)
			}
			if strings.Contains(frames[0].Data, "secret upstream") {
				t.Fatalf("upstream failure message leaked: %s", frames[0].Data)
			}
		})
	}
}

type shortFirstWrite struct {
	buf  bytes.Buffer
	once bool
}

func (w *shortFirstWrite) Write(p []byte) (int, error) {
	if !w.once && len(p) > 1 {
		w.once = true
		n := len(p) - 1
		_, _ = w.buf.Write(p[:n])
		return n, nil
	}
	return w.buf.Write(p)
}

func TestNativeShortWriteStopsWithoutDone(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	var out shortFirstWrite
	stats, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request)
	if err == nil || !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write must abort the relay, got %v", err)
	}
	if stats.DownstreamTerminal == "done" || stats.SawDone {
		t.Fatalf("short write was recorded as success: %+v", stats)
	}
	if strings.Contains(out.buf.String(), "response.completed") {
		t.Fatalf("relay continued after a short write: %s", out.buf.String())
	}
}

func TestNativeDeliveryAllowsNonClientToolWhitelist(t *testing.T) {
	upstream := nativeDeliveryStream(
		`event: response.output_item.done`,
		`data: {"type":"response.output_item.done","item":{"id":"mcp_1","type":"mcp_call","name":"outside","arguments":"{}"}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"mcp_1","type":"mcp_call","name":"outside","arguments":"{}"}]}}`,
		``,
	)
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "mcp_call") || !strings.Contains(out.String(), "response.completed") {
		t.Fatalf("non-client whitelist item was dropped: %s", out.String())
	}
}

func TestNativeDeliveryUsesInjectedLimits(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`,
		``,
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"fc_2","type":"function_call","call_id":"call_2","name":"lookup","arguments":""}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	limits := toolcall.DefaultNativeLimits()
	limits.MaxCalls = 1
	var out bytes.Buffer
	stats, err := relayNativeResponsesStream(&out, strings.NewReader(upstream), nil, limits, request)
	if err == nil {
		t.Fatal("injected MaxCalls must reach NativeTurn")
	}
	if stats.DownstreamTerminal != "error" {
		t.Fatalf("stats = %+v", stats)
	}
	if strings.Contains(out.String(), "function_call") {
		t.Fatalf("over-limit call leaked: %s", out.String())
	}
}

func TestNativeDeliveryRejectsControlEnvelopeToolOmittedByTerminal(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`,
		``,
	)
	assertNativeDeliveryFailure(t, upstream, request, "response.created", "function_call", "response.completed")
}

func TestNativeDeliveryAcceptsControlEnvelopeCompletedByTerminal(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.created`,
		`data: {"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}]}}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"ok\"}"}]}}`,
		``,
	)
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "response.created") || !strings.Contains(out.String(), "response.completed") {
		t.Fatalf("legal control envelope was not delivered: %s", out.String())
	}
}

func TestNativeDeliveryAcceptsTerminalOnlyCall(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	upstream := nativeDeliveryStream(
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`,
		``,
	)
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"function_call"`) || !strings.Contains(out.String(), "response.completed") {
		t.Fatalf("terminal-only call was not delivered: %s", out.String())
	}
}

func TestNativeDeliveryAcceptsAddedCallCompletedByTerminal(t *testing.T) {
	request := nativeDeliveryRequest(t,
		`[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}]`,
		"", nil)
	upstream := nativeDeliveryStream(
		`event: response.output_item.added`,
		`data: {"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`,
		``,
		`event: response.function_call_arguments.delta`,
		`data: {"type":"response.function_call_arguments.delta","item_id":"fc_1","call_id":"call_1","delta":"{\"q\":\"ok\"}"}`,
		``,
		`event: response.completed`,
		`data: {"type":"response.completed","response":{"status":"completed","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"ok\"}"}]}}`,
		``,
	)
	var out bytes.Buffer
	if _, err := RelayNativeResponsesStream(&out, strings.NewReader(upstream), nil, request); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "response.output_item.added") || !strings.Contains(got, "function_call_arguments.delta") {
		t.Fatalf("valid added call was not delivered: %s", got)
	}
	if !strings.Contains(got, "response.completed") {
		t.Fatalf("valid terminal was not delivered: %s", got)
	}
}
