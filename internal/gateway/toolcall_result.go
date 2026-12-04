package gateway

import (
	"encoding/json"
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
		return turn, err
	}
	if err := turn.Validate(); err != nil {
		return turn, err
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
	return toolcall.ValidateNativeResponsesTurn(raw, request, finish)
}

func writeToolCallResultError(w http.ResponseWriter, err error) {
	WriteClassifiedErr(w, executor.NewExecutionError(executor.Classified{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Code:    "invalid_upstream_tool_call",
		Type:    "api_error",
		Message: err.Error(),
	}, nil))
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
