package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

type proxyToolCall struct {
	ID        string
	Name      string
	Arguments string
}

func appendToolNameFragment(call *proxyToolCall, fragment string) {
	if call == nil || fragment == "" {
		return
	}
	if call.Name == "" {
		call.Name = fragment
		return
	}
	if fragment == call.Name {
		return
	}
	if strings.HasPrefix(fragment, call.Name) {
		call.Name = fragment
		return
	}
	call.Name += fragment
}

func findToolCallIndexByID(calls map[int]*proxyToolCall, id string) (int, bool) {
	if id == "" {
		return 0, false
	}
	found := -1
	for index, call := range calls {
		if call != nil && call.ID == id && (found < 0 || index < found) {
			found = index
		}
	}
	return found, found >= 0
}

func toolCallHasConflictingID(call *proxyToolCall, id string) bool {
	return call != nil && call.ID != "" && id != "" && call.ID != id
}

func proxyToolCallItem(requestID string, callIndex int, call proxyToolCall) map[string]any {
	namespace, name, custom := translate.DecodeCustomToolName(call.Name)
	if !custom {
		return responseFunctionCallItem(requestID, callIndex, call)
	}
	input := ""
	if raw := strings.TrimSpace(call.Arguments); raw != "" {
		var payload struct {
			Input string `json:"input"`
		}
		if json.Unmarshal([]byte(raw), &payload) == nil {
			input = payload.Input
		} else {
			input = call.Arguments
		}
	}
	item := map[string]any{
		"id": fmt.Sprintf("ctc_%s_%d", requestID, callIndex), "type": "custom_tool_call", "status": "completed",
		"call_id": call.ID, "name": name, "input": input,
	}
	if namespace != "" {
		item["namespace"] = namespace
	}
	return item
}

func decodeOpenAIToolCalls(raw json.RawMessage) []proxyToolCall {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var source []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &source) != nil {
		return nil
	}
	calls := make([]proxyToolCall, 0, len(source))
	for _, call := range source {
		if call.Function.Name == "" {
			continue
		}
		arguments := strings.TrimSpace(call.Function.Arguments)
		if arguments == "" {
			arguments = "{}"
		}
		if _, _, custom := translate.DecodeCustomToolName(call.Function.Name); !custom && !json.Valid([]byte(arguments)) {
			normalized, _ := translate.NormalizeToolCallArguments(arguments)
			arguments = normalized
		}
		calls = append(calls, proxyToolCall{ID: call.ID, Name: call.Function.Name, Arguments: arguments})
	}
	return calls
}

// normalizeProxyToolCallArguments makes every function call carry valid JSON
// arguments. It never fails the turn: a call the model mangled or left
// unfinished keeps only the fields it completed, so the client can run the tool
// and hand the validation error back to the model instead of the client
// aborting the whole round with "arguments are invalid JSON".
func normalizeProxyToolCallArguments(calls []proxyToolCall) bool {
	changed := false
	for index := range calls {
		call := &calls[index]
		if _, _, custom := translate.DecodeCustomToolName(call.Name); custom {
			continue
		}
		normalized, normalizedChanged := translate.NormalizeToolCallArguments(call.Arguments)
		call.Arguments = normalized
		if normalizedChanged {
			changed = true
		}
	}
	return changed
}

func (h *Handler) PrepareCompatibilityExecution(r *http.Request, request translate.ChatRequest) (Execution, error) {
	if len(request.Messages) == 0 {
		return Execution{}, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "input messages required"}
	}
	return h.PrepareChatExecution(r, request)
}

func (h *Handler) finishCompatibility(execution Execution, accountID, provider, routing, status string, ttfb int, stats *StreamRelayStats, err error, attempts int, resolvedReasoning string) {
	h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, accountID, firstNonEmpty(provider, execution.ProviderFilter), routing, status, ttfb, stats, err, attempts, resolvedReasoning)
}
