package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

func TestValidateNativeResponsesToolOutput(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolResponses, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	valid := json.RawMessage(`{"status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"a\"}"}]}`)
	if err := validateNativeResponsesToolOutput(valid, request); err != nil {
		t.Fatalf("valid native Responses body rejected: %v", err)
	}
	truncated := json.RawMessage(`{"status":"completed","output":[{"type":"function_call","call_id":"call_1","name":"read_file","arguments":"{\"path\":"}]}`)
	if err := validateNativeResponsesToolOutput(truncated, request); err == nil {
		t.Fatal("truncated native Responses arguments accepted")
	}
	missing := json.RawMessage(`{"status":"completed","output":[]}`)
	if err := validateNativeResponsesToolOutput(missing, request); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("missing required call error = %v", err)
	}
}

func TestCanonicalNonStreamTurnRejectsInvalidOrMissingCalls(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := canonicalNonStreamTurn(request, executor.ChatResult{
		ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":"}}]`),
	}); err == nil || !strings.Contains(err.Error(), "read_file") {
		t.Fatalf("truncated arguments error = %v", err)
	}
	if _, err := canonicalNonStreamTurn(request, executor.ChatResult{Content: "plain text"}); err == nil || !strings.Contains(err.Error(), "required") {
		t.Fatalf("missing required call error = %v", err)
	}
	valid, err := canonicalNonStreamTurn(request, executor.ChatResult{
		ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a\"}"}}]`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if valid.Status != toolcall.TurnToolCalls || len(valid.Calls) != 1 || string(valid.Calls[0].Arguments) != `{"path":"a"}` {
		t.Fatalf("valid turn = %+v", valid)
	}
}
