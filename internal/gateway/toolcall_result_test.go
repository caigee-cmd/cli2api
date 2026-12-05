package gateway

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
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
	// A required-choice gap is a non-fatal diagnostic: the empty turn is still
	// delivered instead of being reported as an unavailable account.
	missing := json.RawMessage(`{"status":"completed","output":[]}`)
	delivery, err := toolcall.NewNativeTurn(request).Finish(missing, "stop")
	if err != nil {
		t.Fatalf("required gap must stay deliverable: %v", err)
	}
	if len(delivery.Diagnostics) == 0 {
		t.Fatalf("diagnostics = %+v", delivery.Diagnostics)
	}
}

func TestCanonicalNonStreamTurnRejectsInvalidOrMissingCalls(t *testing.T) {
	tools := json.RawMessage(`[{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]`)
	request, err := toolcall.ParseRequest(toolcall.ProtocolChat, tools, json.RawMessage(`"required"`), nil, toolcall.RepairSafe)
	if err != nil {
		t.Fatal(err)
	}
	_, err = canonicalNonStreamTurn(request, executor.ChatResult{
		ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":"}}]`),
	})
	if err == nil || !strings.Contains(err.Error(), "read_file") {
		t.Fatalf("truncated arguments error = %v", err)
	}
	assertToolValidationIsRequestScoped(t, err)

	// A required-choice gap delivers an empty completed turn with a diagnostic.
	turn, err := canonicalNonStreamTurn(request, executor.ChatResult{Content: "plain text"})
	if err != nil {
		t.Fatalf("required gap must stay deliverable: %v", err)
	}
	if turn.Status != toolcall.TurnCompleted || len(turn.Calls) != 0 {
		t.Fatalf("turn = %+v", turn)
	}
	if len(turn.Diagnostics) == 0 || !strings.Contains(turn.Diagnostics[0], "required") {
		t.Fatalf("diagnostics = %+v", turn.Diagnostics)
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

// assertToolValidationIsRequestScoped proves a failed tool turn is classified as
// an invalid request: it must never fail over to another account or cool this
// one down the way an unavailable account would.
func assertToolValidationIsRequestScoped(t *testing.T, err error) {
	t.Helper()
	var execErr *executor.ExecutionError
	if !errors.As(err, &execErr) {
		t.Fatalf("expected an ExecutionError, got %v", err)
	}
	if execErr.Classified.Kind != accounts.KindInvalidRequest {
		t.Fatalf("kind = %q, want %q", execErr.Classified.Kind, accounts.KindInvalidRequest)
	}
	if execErr.Classified.Failover || execErr.Classified.Cooldown != 0 {
		t.Fatalf("must not fail over or cool down: %+v", execErr.Classified)
	}
	if execErr.Classified.Scope != "request" {
		t.Fatalf("scope = %q, want request", execErr.Classified.Scope)
	}
}
