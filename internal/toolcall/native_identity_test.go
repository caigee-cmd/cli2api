package toolcall

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNativeTurnAcceptsLateBindingCallIDAndItem(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	if err := turn.Observe("response.function_call_arguments.delta", []byte(`{"type":"response.function_call_arguments.delta","call_id":"call_1","name":"lookup","delta":"{}"}`)); err != nil {
		t.Fatal(err)
	}
	if err := turn.Observe("response.output_item.done", []byte(`{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := turn.Finish(nativeTerminalResponse(`[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`), "stop"); err != nil {
		t.Fatal(err)
	}
}

func TestNativeTurnAcceptsNonEmptyCustomCompletion(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"custom","name":"exec"}]`, "", nil)
	turn := NewNativeTurn(request)
	if err := turn.Observe("response.output_item.added", []byte(`{"type":"response.output_item.added","item":{"id":"ct_1","type":"custom_tool_call","call_id":"call_1","name":"exec","input":""}}`)); err != nil {
		t.Fatal(err)
	}
	if err := turn.Observe("response.custom_tool_call_input.done", []byte(`{"type":"response.custom_tool_call_input.done","item_id":"ct_1","input":"pwd"}`)); err != nil {
		t.Fatal(err)
	}
	plan, err := turn.Finish(nativeTerminalResponse(`[{"id":"ct_1","type":"custom_tool_call","call_id":"call_1","name":"exec","input":"pwd"}]`), "stop")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Calls) != 1 || plan.Calls[0].Input != "pwd" {
		t.Fatalf("custom plan lost input: %+v", plan.Calls)
	}
}

func TestNativeTurnRejectsTerminalWithoutCallID(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	if err := turn.Observe("response.output_item.added", []byte(`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`)); err != nil {
		t.Fatal(err)
	}
	_, err := turn.Finish(nativeTerminalResponse(`[{"id":"fc_1","type":"function_call","name":"lookup","arguments":"{}"}]`), "stop")
	if err == nil || !strings.Contains(err.Error(), "call id") {
		t.Fatalf("terminal without call_id must be rejected, got %v", err)
	}
}

func TestNativeTurnDeliversNamespaceMismatchWithNote(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","namespace":"ns1","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	delivery, err := turn.Finish(nativeTerminalResponse(`[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","namespace":"ns2","arguments":"{}"}]`), "stop")
	if err != nil {
		t.Fatalf("namespace mismatch must stay deliverable: %v", err)
	}
	if len(delivery.Calls) != 1 || delivery.Calls[0].Note == "" {
		t.Fatalf("delivery = %+v", delivery)
	}
}

func TestNativeTurnRejectsArgumentDoneNameConflict(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}},{"type":"function","name":"other","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	if err := turn.Observe("response.output_item.added", []byte(`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`)); err != nil {
		t.Fatal(err)
	}
	done := `{"type":"response.function_call_arguments.done","item_id":"fc_1","call_id":"call_1","name":"other","arguments":"{}"}`
	if err := turn.Observe("response.function_call_arguments.done", []byte(done)); err == nil {
		t.Fatal("argument completion name conflict must be rejected")
	}
}

func TestNativeTurnRejectsCompletedEventWithIncompleteBody(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	body := json.RawMessage(`{"id":"resp_1","status":"incomplete","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}`)
	_, err := NewNativeTurn(request).Finish(body, "stop")
	if err == nil {
		t.Fatal("response.completed with status=incomplete must not deliver a tool call")
	}
}
