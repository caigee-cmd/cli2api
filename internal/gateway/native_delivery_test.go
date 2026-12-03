package gateway

import (
	"bytes"
	"encoding/json"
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
