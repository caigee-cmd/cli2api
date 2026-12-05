package toolcall

import (
	"encoding/json"
	"strings"
	"testing"
)

func nativeTestRequest(t *testing.T, tools, choice string, parallel *bool) Request {
	t.Helper()
	var choiceRaw json.RawMessage
	if choice != "" {
		choiceRaw = json.RawMessage(choice)
	}
	request, err := ParseRequest(ProtocolResponses, json.RawMessage(tools), choiceRaw, parallel, RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func nativeTerminalResponse(output string) json.RawMessage {
	return json.RawMessage(`{"id":"resp_1","status":"completed","output":` + output + `}`)
}

func TestNativeTerminalRejectsEventBodyDisagreement(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	output := `[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`
	cases := []struct {
		name, status, finish string
		wantErr              bool
	}{
		{"completed event with completed body", "completed", "stop", false},
		{"completed event with incomplete body", "incomplete", "stop", true},
		{"incomplete event with completed body", "completed", "length", true},
		{"failed event with completed body", "completed", "error", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := json.RawMessage(`{"id":"resp_1","status":"` + tc.status + `","output":` + output + `}`)
			err := ValidateNativeResponsesTurn(body, request, tc.finish)
			if tc.wantErr && err == nil {
				t.Fatal("event/body disagreement must be rejected")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("consistent terminal was rejected: %v", err)
			}
		})
	}
}

func TestNativeTerminalArgumentsAreStrictAndNeverRepaired(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}]`, "", nil)
	cases := []string{
		"",
		`{"q":`,
		`{"q":"ok"}{"q":"again"}`,
		`{"q":"ok","q":"again"}`,
		`["q"]`,
		`"ok"`,
		`null`,
	}
	for _, arguments := range cases {
		output := `[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":` + strconvQuote(arguments) + `}]`
		if err := ValidateNativeResponsesOutput(nativeTerminalResponse(output), request); err == nil {
			t.Fatalf("arguments %q must be rejected", arguments)
		}
	}
}

func TestNativeTerminalAcceptsCanonicalArgumentsAndEmptyCustomInput(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}]`, "", nil)
	output := `[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"ok\"}"}]`
	if err := ValidateNativeResponsesOutput(nativeTerminalResponse(output), request); err != nil {
		t.Fatal(err)
	}

	customRequest := nativeTestRequest(t, `[{"type":"custom","name":"shell","description":"run"}]`, "", nil)
	customOutput := `[{"id":"ct_1","type":"custom_tool_call","call_id":"call_1","name":"shell","input":""}]`
	if err := ValidateNativeResponsesOutput(nativeTerminalResponse(customOutput), customRequest); err != nil {
		t.Fatal(err)
	}
}

func TestNativeTerminalHonorsChoiceAndParallelConstraints(t *testing.T) {
	parallel := false
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", &parallel)
	two := `[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"},{"id":"fc_2","type":"function_call","call_id":"call_2","name":"lookup","arguments":"{}"}]`
	delivery, err := NewNativeTurn(request).Finish(nativeTerminalResponse(two), "stop")
	if err != nil {
		t.Fatalf("parallel violation must stay deliverable: %v", err)
	}
	if len(delivery.Calls) != 2 || len(delivery.Diagnostics) == 0 {
		t.Fatalf("delivery = %+v", delivery)
	}

	none := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, `"none"`, nil)
	one := `[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`
	delivery, err = NewNativeTurn(none).Finish(nativeTerminalResponse(one), "stop")
	if err != nil {
		t.Fatalf("none violation must stay deliverable: %v", err)
	}
	if len(delivery.Diagnostics) == 0 {
		t.Fatalf("diagnostics = %+v", delivery.Diagnostics)
	}

	required := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, `"required"`, nil)
	delivery, err = NewNativeTurn(required).Finish(nativeTerminalResponse(`[]`), "stop")
	if err != nil {
		t.Fatalf("required gap must stay deliverable: %v", err)
	}
	if len(delivery.Diagnostics) == 0 {
		t.Fatalf("diagnostics = %+v", delivery.Diagnostics)
	}
}

func TestNativeTurnFinishIsIdempotentAndSealsDeltas(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	if err := turn.Observe("response.output_item.added", []byte(`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`)); err != nil {
		t.Fatal(err)
	}
	first, err := turn.Finish(nativeTerminalResponse(`[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`), "stop")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Calls) != 1 {
		t.Fatalf("calls = %d", len(first.Calls))
	}
	if err := turn.Observe("response.function_call_arguments.delta", []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","call_id":"call_1","delta":"{}"}`)); err == nil {
		t.Fatal("Observe after Finish must fail")
	}
	second, secondErr := turn.Finish(nativeTerminalResponse(`[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`), "stop")
	if secondErr != nil || second == nil || len(second.Calls) != 1 {
		t.Fatalf("repeat Finish must return the same plan, got %v %v", second, secondErr)
	}
}

func TestNativeLimitsRejectSuffixBytesBeforeAppend(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	limits := DefaultNativeLimits()
	limits.MaxArgumentBytes = 8
	turn := NewNativeTurn(request, limits)
	if err := turn.Observe("response.function_call_arguments.delta", []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_1","call_id":"call_1","delta":"123456789"}`)); err == nil {
		t.Fatal("oversized argument delta must be rejected")
	}
}

func TestNativeLimitsRejectCompleteOutputSnapshotBytes(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	limits := DefaultNativeLimits()
	limits.MaxArgumentBytes = 8
	turn := NewNativeTurn(request, limits)
	done := `{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"123456789\"}"}}`
	if err := turn.Observe("response.output_item.done", []byte(done)); err == nil {
		t.Fatal("oversized completed output item must be rejected")
	}
}

func TestNativeLimitsRejectCallCount(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	limits := DefaultNativeLimits()
	limits.MaxCalls = 1
	turn := NewNativeTurn(request, limits)
	for _, id := range []string{"fc_1", "fc_2"} {
		payload := `{"type":"response.output_item.added","item":{"id":"` + id + `","type":"function_call","call_id":"` + id + `","name":"lookup","arguments":""}}`
		if id == "fc_2" {
			if err := turn.Observe("response.output_item.added", []byte(payload)); err == nil {
				t.Fatal("call count over the limit must be rejected")
			}
			continue
		}
		if err := turn.Observe("response.output_item.added", []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestNativeTerminalRejectsUnknownExecutableItem(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	output := `[{"id":"x","type":"computer_call","call_id":"c","name":"computer"}]`
	err := ValidateNativeResponsesOutput(nativeTerminalResponse(output), request)
	if err == nil {
		t.Fatal("unknown executable item must be rejected")
	}
	if !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("expected unsupported item error, got %v", err)
	}
}

func TestNativeTurnRejectsTerminalThatOmitsVisibleParallelCall(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	for _, id := range []string{"fc_1", "fc_2"} {
		added := `{"type":"response.output_item.added","item":{"id":"` + id + `","type":"function_call","call_id":"call_` + id + `","name":"lookup","arguments":""}}`
		if err := turn.Observe("response.output_item.added", []byte(added)); err != nil {
			t.Fatal(err)
		}
		done := `{"type":"response.output_item.done","item":{"id":"` + id + `","type":"function_call","call_id":"call_` + id + `","name":"lookup","arguments":"{}"}}`
		if err := turn.Observe("response.output_item.done", []byte(done)); err != nil {
			t.Fatal(err)
		}
	}
	terminal := `[{"id":"fc_1","type":"function_call","call_id":"call_fc_1","name":"lookup","arguments":"{}"}]`
	if _, err := turn.Finish(nativeTerminalResponse(terminal), "stop"); err == nil {
		t.Fatal("terminal must not silently omit a visible completed call")
	}
}

func TestNativeTurnAcceptsInterleavedCallsWithMatchingTerminal(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	events := []struct {
		name string
		data string
	}{
		{"response.output_item.added", `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`},
		{"response.output_item.added", `{"type":"response.output_item.added","item":{"id":"fc_2","type":"function_call","call_id":"call_2","name":"lookup","arguments":""}}`},
		{"response.output_item.done", `{"type":"response.output_item.done","item":{"id":"fc_2","type":"function_call","call_id":"call_2","name":"lookup","arguments":"{}"}}`},
		{"response.output_item.done", `{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}}`},
	}
	for _, event := range events {
		if err := turn.Observe(event.name, []byte(event.data)); err != nil {
			t.Fatal(err)
		}
	}
	terminal := `[{"id":"fc_2","type":"function_call","call_id":"call_2","name":"lookup","arguments":"{}"},{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`
	plan, err := turn.Finish(nativeTerminalResponse(terminal), "stop")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Calls) != 2 {
		t.Fatalf("calls = %d", len(plan.Calls))
	}
}

func TestNativeTurnRejectsConflictingIdentity(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	first := `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`
	if err := turn.Observe("response.output_item.added", []byte(first)); err != nil {
		t.Fatal(err)
	}
	second := `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_2","name":"lookup","arguments":""}}`
	if err := turn.Observe("response.output_item.added", []byte(second)); err == nil {
		t.Fatal("an item id must not switch call_id")
	}
}

func TestNativeTurnRejectsOutputIndexReuse(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	first := `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`
	if err := turn.Observe("response.output_item.added", []byte(first)); err != nil {
		t.Fatal(err)
	}
	second := `{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_2","type":"function_call","call_id":"call_2","name":"lookup","arguments":""}}`
	if err := turn.Observe("response.output_item.added", []byte(second)); err == nil {
		t.Fatal("output_index must not switch to another item id")
	}
}

func TestNativeTurnRejectsControlEnvelopeToolOmittedByTerminal(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn := NewNativeTurn(request)
	created := `{"type":"response.created","response":{"id":"resp_1","status":"in_progress","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]}}`
	if err := turn.Observe("response.created", []byte(created)); err != nil {
		t.Fatal(err)
	}
	if _, err := turn.Finish(nativeTerminalResponse(`[]`), "stop"); err == nil {
		t.Fatal("a tool item embedded in response.created must not disappear")
	}
}

func TestNativeTurnAllowsEmptyIncompleteButRejectsToolIncomplete(t *testing.T) {
	request := nativeTestRequest(t, `[]`, "", nil)
	turn := NewNativeTurn(request)
	if _, err := turn.Finish(json.RawMessage(`{"id":"resp_1","status":"incomplete","output":[]}`), "length"); err != nil {
		t.Fatalf("tool-free incomplete should remain native truncation: %v", err)
	}

	request = nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
	turn = NewNativeTurn(request)
	added := `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`
	if err := turn.Observe("response.output_item.added", []byte(added)); err != nil {
		t.Fatal(err)
	}
	incomplete := json.RawMessage(`{"id":"resp_1","status":"incomplete","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":"}]}`)
	if _, err := turn.Finish(incomplete, "length"); err == nil {
		t.Fatal("a tool-bearing incomplete turn must be rejected")
	}
}

func FuzzNativeTurnNeverDeliversAnOmittedVisibleCall(f *testing.F) {
	f.Add(`[]`)
	f.Add(`[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`)
	f.Add(`[{"type":"message"}]`)
	f.Fuzz(func(t *testing.T, terminalOutput string) {
		request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`, "", nil)
		turn := NewNativeTurn(request)
		added := `{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`
		if err := turn.Observe("response.output_item.added", []byte(added)); err != nil {
			t.Fatal(err)
		}
		plan, err := turn.Finish(nativeTerminalResponse(terminalOutput), "stop")
		if err == nil && len(plan.Calls) == 0 {
			t.Fatalf("terminal output %q dropped a visible call", terminalOutput)
		}
	})
}

func TestNativeDeliveryContainsFinalIdentityAndFullArguments(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}}]`, "", nil)
	turn := NewNativeTurn(request)
	if err := turn.Observe("response.output_item.added", []byte(`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","name":"lookup","arguments":""}}`)); err != nil {
		t.Fatal(err)
	}
	terminal := `[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"ok\"}"}]`
	delivery, err := turn.Finish(nativeTerminalResponse(terminal), "stop")
	if err != nil {
		t.Fatal(err)
	}
	if len(delivery.Calls) != 1 || delivery.Calls[0].CallID != "call_1" || delivery.Calls[0].Arguments != `{"q":"ok"}` {
		t.Fatalf("delivery lost final identity/arguments: %+v", delivery.Calls)
	}
}

func BenchmarkNativeTurnFinish(b *testing.B) {
	request, err := ParseRequest(ProtocolResponses,
		json.RawMessage(`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`), nil, nil, RepairSafe)
	if err != nil {
		b.Fatal(err)
	}
	added := []byte(`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":""}}`)
	terminal := nativeTerminalResponse(`[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}"}]`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		turn := NewNativeTurn(request)
		if err := turn.Observe("response.output_item.added", added); err != nil {
			b.Fatal(err)
		}
		if _, err := turn.Finish(terminal, "stop"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestNativeTurnComparesLargeIntegersWithoutFloatRounding(t *testing.T) {
	request := nativeTestRequest(t, `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"]}}]`, "", nil)
	turn := NewNativeTurn(request)
	done := `{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"n\":9007199254740993}"}}`
	if err := turn.Observe("response.output_item.done", []byte(done)); err != nil {
		t.Fatal(err)
	}
	terminal := `[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"n\":9007199254740992}"}]`
	if _, err := turn.Finish(nativeTerminalResponse(terminal), "stop"); err == nil {
		t.Fatal("different large integers must not reconcile as equal")
	}
}

func strconvQuote(value string) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
