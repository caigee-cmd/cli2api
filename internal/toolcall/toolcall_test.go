package toolcall

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseRequestCanonicalChoiceAndSpecs(t *testing.T) {
	tools := json.RawMessage(`[
		{"type":"function","function":{"name":"read_file","description":"read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}},
		{"type":"function","function":{"name":"write_file","parameters":{"type":"object","properties":{"path":{"type":"string"},"body":{"type":"string"}},"required":["path"]}}}
	]`)
	request, err := ParseRequest(ProtocolChat, tools, json.RawMessage(`{"type":"function","function":{"name":"read_file"}}`), boolPtr(false), RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	if len(request.Specs) != 2 || request.Specs[0].Name != "read_file" {
		t.Fatalf("specs = %+v", request.Specs)
	}
	if request.Choice.Mode != ChoiceNamed || request.Choice.Name != "read_file" {
		t.Fatalf("choice = %+v", request.Choice)
	}
	if request.Policy.Parallel == nil || *request.Policy.Parallel {
		t.Fatalf("parallel = %+v", request.Policy.Parallel)
	}
	if request.Policy.Repair != RepairSafe {
		t.Fatalf("repair = %q", request.Policy.Repair)
	}
}

func TestParseRequestRejectsUndeclaredNamedTool(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`)
	_, err := ParseRequest(ProtocolChat, tools, json.RawMessage(`{"type":"function","function":{"name":"shell"}}`), nil, RepairSafe)
	if err == nil || !strings.Contains(err.Error(), "undeclared") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseRequestRejectsRequiredWithoutTools(t *testing.T) {
	_, err := ParseRequest(ProtocolChat, nil, json.RawMessage(`"required"`), nil, RepairSafe)
	if err == nil {
		t.Fatal("expected required without tools to fail")
	}
}

func TestParseRequestRejectsDuplicateToolNames(t *testing.T) {
	tools := json.RawMessage(`[
		{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}},
		{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}
	]`)
	_, err := ParseRequest(ProtocolChat, tools, nil, nil, RepairSafe)
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseRequestRejectsInvalidSchema(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":"not-an-object"}}}]`)
	_, err := ParseRequest(ProtocolChat, tools, nil, nil, RepairSafe)
	if err == nil || !strings.Contains(err.Error(), "properties") {
		t.Fatalf("err = %v", err)
	}
}

func TestReducerStableIDAcrossFragments(t *testing.T) {
	request, parseErr := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]`), nil, nil, RepairSafe)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	reducer := NewReducer(request)
	chunks := []ChatDelta{
		{ToolCalls: []ChatToolDelta{{ID: "call_1", Name: "read_file", Arguments: `{"path":`}}},
		{ToolCalls: []ChatToolDelta{{Arguments: `"a.go"}`}}},
	}
	for index := range chunks {
		if _, err := reducer.Absorb(chunks[index]); err != nil {
			t.Fatal(err)
		}
	}
	result, err := reducer.Finish("done")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != TurnToolCalls || len(result.Calls) != 1 {
		t.Fatalf("result = %+v", result)
	}
	if string(result.Calls[0].Arguments) != `{"path":"a.go"}` {
		t.Fatalf("args = %s", result.Calls[0].Arguments)
	}
}

func TestReducerSeparatesSameNameDifferentID(t *testing.T) {
	request, _ := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`), nil, nil, RepairSafe)
	reducer := NewReducer(request)
	zero := 0
	chunks := []ChatDelta{
		{ToolCalls: []ChatToolDelta{{Index: &zero, ID: "call_1", Name: "read_file", Arguments: `{"path":"a"}`}}},
		{ToolCalls: []ChatToolDelta{{Index: &zero, ID: "call_2", Name: "read_file", Arguments: `{"path":"b"}`}}, FinishReason: "tool_calls"},
	}
	for index := range chunks {
		if _, err := reducer.Absorb(chunks[index]); err != nil {
			t.Fatal(err)
		}
	}
	result, err := reducer.Finish("done")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Calls) != 2 {
		t.Fatalf("calls = %+v", result.Calls)
	}
	if string(result.Calls[0].Arguments) != `{"path":"a"}` || string(result.Calls[1].Arguments) != `{"path":"b"}` {
		t.Fatalf("calls = %+v", result.Calls)
	}
}

func TestReducerRejectsMissingTerminalFrame(t *testing.T) {
	reducer := NewReducer(Request{})
	if _, err := reducer.Absorb(ChatDelta{Content: "partial"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("eof")
	if err == nil || result.Status != TurnTruncated {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestReducerRejectsTruncatedArguments(t *testing.T) {
	request, _ := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"run","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]}}}]`), nil, nil, RepairSafe)
	reducer := NewReducer(request)
	if _, err := reducer.Absorb(ChatDelta{ToolCalls: []ChatToolDelta{{ID: "call_1", Name: "run", Arguments: `{"cmd":"rm -rf /tmp/fo`}}, FinishReason: "tool_calls"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err == nil || result.Status != TurnInvalid {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestReducerRequiredChoiceViolation(t *testing.T) {
	request, _ := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`), json.RawMessage(`"required"`), nil, RepairSafe)
	reducer := NewReducer(request)
	if _, err := reducer.Absorb(ChatDelta{Content: "I cannot call tools."}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err != nil {
		t.Fatalf("required-choice gap must stay deliverable: %v", err)
	}
	if result.Status != TurnCompleted {
		t.Fatalf("status = %v", result.Status)
	}
	if len(result.Diagnostics) == 0 || !strings.Contains(result.Diagnostics[0], "required") {
		t.Fatalf("diagnostics = %+v", result.Diagnostics)
	}
}

func TestReducerNoneChoiceViolation(t *testing.T) {
	request, _ := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`), json.RawMessage(`"none"`), nil, RepairSafe)
	reducer := NewReducer(request)
	if _, err := reducer.Absorb(ChatDelta{ToolCalls: []ChatToolDelta{{ID: "call_1", Name: "read_file", Arguments: `{}`}}, FinishReason: "tool_calls"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err != nil {
		t.Fatalf("none-choice violation must stay deliverable: %v", err)
	}
	if result.Status != TurnToolCalls || len(result.Calls) != 1 {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Diagnostics) == 0 || !strings.Contains(strings.Join(result.Diagnostics, " "), "none") {
		t.Fatalf("diagnostics = %+v", result.Diagnostics)
	}
}

func TestReducerRejectsToolCallsFinishWithoutCalls(t *testing.T) {
	reducer := NewReducer(Request{})
	if _, err := reducer.Absorb(ChatDelta{Content: "no call", FinishReason: "tool_calls"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err == nil || result.Status != TurnInvalid {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestReducerRejectsLengthFinishEvenWhenArgumentsParse(t *testing.T) {
	request, _ := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]`), nil, nil, RepairSafe)
	reducer := NewReducer(request)
	if _, err := reducer.Absorb(ChatDelta{ToolCalls: []ChatToolDelta{{ID: "call_1", Name: "read_file", Arguments: `{"path":"a"}`}}, FinishReason: "length"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err != nil || result.Status != TurnTruncated {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestReducerDeliversUnsolicitedCallWhenRequestDeclaresNoTools(t *testing.T) {
	reducer := NewReducer(Request{})
	if _, err := reducer.Absorb(ChatDelta{ToolCalls: []ChatToolDelta{{ID: "call_1", Name: "read_file", Arguments: `{"path":"a"}`}}, FinishReason: "tool_calls"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err != nil {
		t.Fatalf("undeclared call must stay deliverable: %v", err)
	}
	if len(result.Calls) != 1 || result.Calls[0].Note == "" {
		t.Fatalf("result = %+v", result)
	}
	out := RenderChat(result)
	if len(out.Calls) != 1 || out.Calls[0].Name != "read_file" {
		t.Fatalf("rendered = %+v", out)
	}
}

func TestReducerDeliversUndeclaredToolWithNote(t *testing.T) {
	request, _ := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}]`), nil, nil, RepairSafe)
	reducer := NewReducer(request)
	if _, err := reducer.Absorb(ChatDelta{ToolCalls: []ChatToolDelta{{ID: "call_1", Name: "send_message", Arguments: `{"to":"x"}`}}, FinishReason: "tool_calls"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Calls) != 1 || !strings.Contains(result.Calls[0].Note, "not declared") {
		t.Fatalf("result = %+v", result)
	}
}

func TestReducerDeliversSchemaMismatchWithNote(t *testing.T) {
	request, _ := ParseRequest(ProtocolChat, json.RawMessage(`[{"type":"function","function":{"name":"run_code","parameters":{"type":"object","properties":{"description":{"type":"string"}},"required":["description"]}}}]`), nil, nil, RepairSafe)
	reducer := NewReducer(request)
	if _, err := reducer.Absorb(ChatDelta{ToolCalls: []ChatToolDelta{{ID: "call_1", Name: "run_code", Arguments: `{"code":"ls"}`}}, FinishReason: "tool_calls"}); err != nil {
		t.Fatal(err)
	}
	result, err := reducer.Finish("done")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Calls) != 1 || !strings.Contains(result.Calls[0].Note, "schema") {
		t.Fatalf("result = %+v", result)
	}
	if string(result.Calls[0].Arguments) != `{"code":"ls"}` {
		t.Fatalf("args = %s", result.Calls[0].Arguments)
	}
}

func TestRenderMessagesAndResponsesRejectInvalidTurn(t *testing.T) {
	invalid := TurnResult{Status: TurnInvalid, Error: "bad arguments", Calls: []Call{{Name: "read_file", InternalID: "call_1", Status: CallInvalid}}}
	if _, err := RenderMessagesBlocks(invalid); err == nil {
		t.Fatal("messages renderer accepted an invalid turn")
	}
	if _, err := RenderResponsesItems(invalid); err == nil {
		t.Fatal("responses renderer accepted an invalid turn")
	}
}

func TestValidateArgumentsResolvesLocalSchemaRefs(t *testing.T) {
	spec := Spec{Name: "read_file", Parameters: json.RawMessage(`{
		"type":"object",
		"properties":{"file":{"$ref":"#/$defs/file"}},
		"required":["file"],
		"$defs":{"file":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}
	}`)}
	if _, _, err := ValidateArguments(spec, `{"file":{}}`, RepairSafe); err == nil || !strings.Contains(err.Error(), "path") {
		t.Fatalf("missing $ref required property error = %v", err)
	}
	if _, _, err := ValidateArguments(spec, `{"file":{"path":"README.md"}}`, RepairSafe); err != nil {
		t.Fatalf("valid $ref arguments rejected: %v", err)
	}
	rootRef := Spec{Name: "root_ref", Parameters: json.RawMessage(`{"$ref":"#/$defs/root","$defs":{"root":{"type":"object","properties":{"value":{"type":"integer"}},"required":["value"]}}}`)}
	if _, _, err := ValidateArguments(rootRef, `{"value":"not-an-integer"}`, RepairSafe); err == nil {
		t.Fatal("root $ref accepted a non-integer")
	}
	external := Spec{Name: "external", Parameters: json.RawMessage(`{"$ref":"https://example.com/schema.json"}`)}
	if err := ValidateSchema(external.Parameters); err == nil {
		t.Fatal("external $ref was accepted as a local schema")
	}
}

func TestRenderChatMarksToolCalls(t *testing.T) {
	result := TurnResult{Status: TurnToolCalls, UpstreamTerminal: "done", FinishReason: "stop", Calls: []Call{{InternalID: "call_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a"}`), Status: CallCompleted}}}
	out := RenderChat(result)
	if out.FinishReason != "tool_calls" {
		t.Fatalf("finish = %q", out.FinishReason)
	}
	if len(out.Calls) != 1 || out.Calls[0].Name != "read_file" {
		t.Fatalf("calls = %+v", out.Calls)
	}
}

func TestRenderChatDropsToolCallsFromTruncatedTurn(t *testing.T) {
	out := RenderChat(TurnResult{Status: TurnTruncated, FinishReason: "length", Text: "partial", Calls: []Call{{InternalID: "call_1", Name: "read_file", Arguments: json.RawMessage(`{"path":"a"}`), Status: CallCompleted}}})
	if out.FinishReason != "length" || out.Text != "partial" || len(out.Calls) != 0 {
		t.Fatalf("truncated turn exposed calls: %+v", out)
	}
}

func TestRenderChatDoesNotTurnFailureIntoSavableOutput(t *testing.T) {
	out := RenderChat(TurnResult{Status: TurnInvalid, Error: "bad", Text: "partial", Calls: []Call{{Name: "read_file", Status: CallInvalid}}})
	if out.FinishReason != "error" || out.Text != "" || len(out.Calls) != 0 {
		t.Fatalf("failed turn rendered as success: %+v", out)
	}
}

func boolPtr(value bool) *bool { return &value }
