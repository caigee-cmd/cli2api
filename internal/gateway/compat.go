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

func (h *Handler) PrepareCompatibilityExecution(r *http.Request, request translate.ChatRequest) (Execution, error) {
	return h.prepareCompatibilityExecution(r, request, nil)
}

func (h *Handler) prepareCompatibilityExecution(r *http.Request, request translate.ChatRequest, beforeSideEffects func() error) (Execution, error) {
	if len(request.Messages) == 0 {
		return Execution{}, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "input messages required"}
	}
	return h.prepareExecution(r, request, nil, beforeSideEffects)
}

func (h *Handler) finishCompatibility(execution Execution, accountID, provider, routing, status string, ttfb int, stats *StreamRelayStats, err error, attempts int, resolvedReasoning string) {
	h.finishRequestLog(execution.RequestID, execution.Started, execution.Request, execution.PublicModel, accountID, firstNonEmpty(provider, execution.ProviderFilter), routing, status, ttfb, stats, err, attempts, resolvedReasoning)
}

// finalizeExecution releases the recorder's per-request buffer after the
// non-stream attempt row has been queued. Streaming paths call Finalize from
// finishRelayedStream, after FinishStream has queued the final attempt.
func (h *Handler) finalizeExecution(execution Execution) {
	if h == nil || h.Recorder == nil || execution.RequestID == "" {
		return
	}
	h.Recorder.Finalize(execution.RequestID)
}
