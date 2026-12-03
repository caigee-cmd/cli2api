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

// validateNativeResponsesToolOutput validates a native Responses body without
// rewriting it. The upstream may use function_call or custom_tool_call items;
// both are folded through the same canonical reducer before the body is
// delivered, so a malformed argument or an unmet choice cannot pass through.
func validateNativeResponsesToolOutput(raw json.RawMessage, request toolcall.Request) error {
	var document struct {
		Status            string `json:"status"`
		IncompleteDetails struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Output []struct {
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Input     json.RawMessage `json:"input"`
			CallID    string          `json:"call_id"`
		} `json:"output"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return err
	}
	rawCalls := make([]map[string]any, 0)
	for _, item := range document.Output {
		switch item.Type {
		case "function_call":
			rawCalls = append(rawCalls, map[string]any{
				"id": item.CallID, "type": "function",
				"function": map[string]any{"name": item.Name, "arguments": item.Arguments},
			})
		case "custom_tool_call":
			input := item.Input
			if len(input) == 0 {
				input = json.RawMessage(`""`)
			}
			var text string
			if json.Unmarshal(input, &text) != nil {
				text = string(input)
			}
			arguments, _ := json.Marshal(map[string]string{"input": text})
			rawCalls = append(rawCalls, map[string]any{
				"id": item.CallID, "type": "function",
				"function": map[string]any{"name": item.Name, "arguments": string(arguments)},
			})
		}
	}
	finish := "stop"
	if len(rawCalls) > 0 {
		finish = "tool_calls"
	}
	if document.Status == "incomplete" {
		finish = "length"
	}
	encoded, err := json.Marshal(rawCalls)
	if err != nil {
		return err
	}
	turn, err := toolcall.ReduceChatCompletion(request, "", "", finish, encoded)
	if err != nil {
		return err
	}
	return turn.Validate()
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

func canonicalChatToolCalls(turn toolcall.TurnResult) []any {
	out := make([]any, 0, len(turn.Calls))
	for _, call := range turn.Calls {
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
