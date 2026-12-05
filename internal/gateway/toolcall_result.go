package gateway

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

// canonicalNonStreamTurn validates one buffered provider outcome against the
// request's tool contract. Adapters may normalize bytes, but only the canonical
// reducer is allowed to declare the turn successful.
func canonicalNonStreamTurn(request toolcall.Request, result executor.ChatResult) (toolcall.TurnResult, error) {
	turn, err := toolcall.ReduceChatCompletion(request, result.Content, result.Reasoning, result.FinishReason, result.ToolCalls)
	if err != nil {
		return turn, gatewayToolValidationError(err)
	}
	if err := turn.Validate(); err != nil {
		return turn, gatewayToolValidationError(err)
	}
	return turn, nil
}

// validateNativeResponsesToolOutput delegates to the shared canonical
// validator so the gateway and the executor cannot disagree about a native
// Responses body. When the SSE terminal finish is known it is passed through,
// so event/body disagreement cannot be reintroduced at the HTTP layer.
func validateNativeResponsesToolOutput(raw json.RawMessage, request toolcall.Request, eventFinish ...string) error {
	finish := ""
	if len(eventFinish) > 0 {
		finish = eventFinish[0]
	}
	if err := toolcall.ValidateNativeResponsesTurn(raw, request, finish); err != nil {
		return gatewayToolValidationError(err)
	}
	return nil
}

// gatewayToolValidationError keeps a tool-contract turn failure out of the
// account-health path. A model's bad tool call is a failed request, not an
// unavailable account: it must not fail over or cool down the account. It
// mirrors executor.upstreamToolValidationError for the gateway relay paths, so
// a bare validation error cannot fall through to the unavailable default branch.
func gatewayToolValidationError(err error) error {
	if err == nil {
		return nil
	}
	var execution *executor.ExecutionError
	if errors.As(err, &execution) {
		return err
	}
	return executor.NewExecutionError(executor.Classified{
		Kind:    accounts.KindInvalidRequest,
		Status:  http.StatusBadGateway,
		Code:    "invalid_upstream_tool_call",
		Type:    "api_error",
		Message: err.Error(),
		Scope:   "request",
	}, err)
}

func writeToolCallResultError(w http.ResponseWriter, err error) {
	WriteClassifiedErr(w, gatewayToolValidationError(err))
}

func canonicalChatToolCalls(calls []toolcall.Call) []any {
	out := make([]any, 0, len(calls))
	for _, call := range calls {
		out = append(out, map[string]any{
			"id":   call.InternalID,
			"type": "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": string(call.Arguments),
			},
		})
	}
	return out
}

func canonicalProxyToolCalls(turn toolcall.TurnResult) []proxyToolCall {
	out := make([]proxyToolCall, 0, len(turn.Calls))
	for _, call := range turn.Calls {
		out = append(out, proxyToolCall{ID: call.InternalID, Name: call.Name, Arguments: string(call.Arguments)})
	}
	return out
}
