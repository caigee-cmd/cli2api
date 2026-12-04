package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func (h *Handler) HandleResponses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	bodyReader := decodeRequestBody(w, r, translate.MaxNativeRequestBytes, translate.MaxNativeRequestBytes)
	defer bodyReader.Close()
	if bodyReader.err != nil {
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request", bodyReader.err.Error())
		writeRequestBodyError(w, bodyReader.err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(bodyReader, translate.MaxNativeRequestBytes+1))
	if err != nil {
		code := "invalid_request"
		if isRequestBodyTooLarge(err) {
			code = "request_too_large"
		}
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, code, err.Error())
		if isRequestBodyTooLarge(err) {
			writeRequestBodyError(w, err)
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if len(body) > translate.MaxNativeRequestBytes {
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "request_too_large", "request body too large")
		writeErr(w, http.StatusRequestEntityTooLarge, "invalid_request", "request body too large")
		return
	}
	if id := conversationIDFromRequest(r, body); id != "" {
		r = r.WithContext(WithConversationID(r.Context(), id))
	}
	native, err := translate.ParseNativeResponses(body)
	if err != nil {
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request", err.Error())
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var translated translate.ResponsesTranslation
	compat, compatErr := native.Compat()
	if compatErr == nil {
		translated = compat
	}
	compatRequest := translate.ChatRequest{Model: native.Model(), Stream: native.Stream()}
	if compatErr == nil {
		compatRequest = translated.Chat
	}
	reserveKey, releaseKey := h.keySlotHooks(r)
	defer releaseKey()
	execution, err := h.prepareNativeResponsesExecution(r, native, compatRequest, reserveKey)
	if err != nil {
		h.recordPrepareRejection(r, native.Model(), err)
		writeChatHTTPError(w, err)
		return
	}
	w.Header().Set("X-Request-Id", execution.RequestID)
	execution.ResponseToolNames = translated.ToolNames
	if len(execution.ResponseToolNames) == 0 && execution.NativeRequest != nil {
		execution.ResponseToolNames = translate.ResponseToolNames(execution.NativeRequest.Body())
	}
	// A compatible named aggregation must choose the same member it would for
	// Chat first, then let that selected target decide whether native Responses
	// is available. An incompatible request still requires a native member.
	execution.UseNativeResponses = execution.Route.AggregatePlan != nil && compatErr == nil
	if !execution.UseNativeResponses {
		execution.UseNativeResponses = h.Executor.HasNativeResponsesRoutePrepared(execution.Context, execution.Request, execution.Route)
	}
	if !execution.UseNativeResponses && compatErr != nil {
		classified := executor.Classified{
			Kind:    accounts.KindInvalidRequest,
			Status:  http.StatusBadRequest,
			Code:    "unsupported_request",
			Message: "this Responses request requires a native Responses adapter",
		}
		h.finishCompatibility(execution, "", "", "", accounts.RequestStatusError, 0, nil, executor.NewExecutionError(classified, nil), 0, "")
		h.finalizeExecution(execution)
		writeTypedErr(w, classified.Status, openaiErrorType(classified), classified.Code, classified.Message)
		return
	}
	if execution.Request.Stream {
		h.handleResponsesStream(w, r, execution)
		return
	}
	if execution.UseNativeResponses {
		nativeResult, err := h.Executor.NativeResponsesNonStreamPrepared(execution.Context, execution.Request, execution.NativeRequest, execution.Route)
		defer h.refreshQuotaAfterUse(nativeResult.PoolAccountID, nativeResult.CooldownModel, nativeResult.AggregateFEFO)
		if err != nil || nativeResult.FinishReason == "error" {
			if err == nil {
				err = fmt.Errorf("upstream Responses request failed")
			}
			h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusError, 0, nil, err, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
			h.finalizeExecution(execution)
			writeChatHTTPError(w, err)
			return
		}
		if nativeResult.CompatResult == nil && execution.Route.Tooling.HasTools() {
			if validateErr := validateNativeResponsesToolOutput(nativeResult.Response, execution.Route.Tooling, nativeResult.FinishReason); validateErr != nil {
				h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusError, 0, nil, validateErr, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
				h.finalizeExecution(execution)
				writeToolCallResultError(w, validateErr)
				return
			}
		}
		if compatResult := nativeResult.CompatResult; compatResult != nil {
			turn, canonicalErr := canonicalNonStreamTurn(execution.Route.Tooling, *compatResult)
			if canonicalErr != nil {
				h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusError, 0, nil, canonicalErr, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
				h.finalizeExecution(execution)
				writeToolCallResultError(w, canonicalErr)
				return
			}
			stats := &StreamRelayStats{
				PromptTokens: ptrInt(compatResult.PromptTokens), CompletionTokens: ptrInt(compatResult.CompletionTokens),
				CacheReadTokens: compatResult.CacheReadTokens, CacheWriteTokens: compatResult.CacheWriteTokens,
				CachedTokens: compatResult.CachedTokens, UsageSource: compatResult.UsageSource, Credits: compatResult.Credits,
				ConsumedCredits: compatResult.ConsumedCredits, Model: compatResult.Model, FinishReason: compatResult.FinishReason,
				UpstreamTerminal: "done", RequestState: "sent",
			}
			response, renderErr := canonicalResponsesResponse(
				execution.RequestID, firstNonEmpty(compatResult.Model, execution.PublicModel), turn, compatResult.PromptTokens, compatResult.CompletionTokens, toolcall.RenderChat(turn).FinishReason,
				compatResult.CacheReadTokens, compatResult.CacheWriteTokens, compatResult.CachedTokens, nil,
			)
			if renderErr != nil {
				h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusError, 0, stats, renderErr, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
				h.finalizeExecution(execution)
				writeToolCallResultError(w, renderErr)
				return
			}
			translate.RestoreResponseToolNames(response, execution.ResponseToolNames)
			if writeErr := writeJSONResult(w, http.StatusOK, response); writeErr != nil {
				stats.DownstreamTerminal, stats.FlushState = "error", "error"
				h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusCanceled, 0, stats, writeErr, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
				h.finalizeExecution(execution)
				return
			}
			stats.DownstreamTerminal, stats.FlushState = "done", "ok"
			h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, responsesRequestStatus(compatResult.FinishReason), 0, stats, nil, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
			h.finalizeExecution(execution)
			return
		}
		stats := &StreamRelayStats{
			PromptTokens: nativeResult.PromptTokens, CompletionTokens: nativeResult.OutputTokens, CachedTokens: nativeResult.CachedTokens,
			FinishReason: nativeResult.FinishReason, UpstreamTerminal: "done", RequestState: "sent",
		}
		response := restoreNativeResponseJSON(nativeResult.Response, execution.ResponseToolNames)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if _, writeErr := w.Write(response); writeErr != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusCanceled, 0, stats, writeErr, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
			h.finalizeExecution(execution)
			return
		}
		stats.DownstreamTerminal, stats.FlushState = "done", "ok"
		h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, responsesRequestStatus(nativeResult.FinishReason), 0, stats, nil, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
		h.finalizeExecution(execution)
		return
	}
	result, err := h.Executor.ChatNonStreamPrepared(execution.Context, execution.Request, execution.Route)
	defer h.refreshQuotaAfterUse(result.PoolAccountID, result.CooldownModel, result.AggregateFEFO)
	if err != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		writeChatHTTPError(w, err)
		return
	}
	turn, canonicalErr := canonicalNonStreamTurn(execution.Route.Tooling, result)
	if canonicalErr != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, nil, canonicalErr, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		writeToolCallResultError(w, canonicalErr)
		return
	}
	requestStatus := responsesRequestStatus(result.FinishReason)
	stats := &StreamRelayStats{
		PromptTokens: ptrInt(result.PromptTokens), CompletionTokens: ptrInt(result.CompletionTokens),
		CacheReadTokens: result.CacheReadTokens, CacheWriteTokens: result.CacheWriteTokens,
		CachedTokens: result.CachedTokens, UsageSource: result.UsageSource, Credits: result.Credits,
		ConsumedCredits: result.ConsumedCredits, Model: result.Model, FinishReason: result.FinishReason,
		UpstreamTerminal: "done", RequestState: "sent",
	}
	response, renderErr := canonicalResponsesResponse(
		execution.RequestID, firstNonEmpty(result.Model, execution.PublicModel), turn, result.PromptTokens, result.CompletionTokens, toolcall.RenderChat(turn).FinishReason,
		result.CacheReadTokens, result.CacheWriteTokens, result.CachedTokens, nil,
	)
	if renderErr != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, stats, renderErr, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		writeToolCallResultError(w, renderErr)
		return
	}
	translate.RestoreResponseToolNames(response, execution.ResponseToolNames)
	if writeErr := writeJSONResult(w, http.StatusOK, response); writeErr != nil {
		stats.DownstreamTerminal, stats.FlushState = "error", "error"
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusCanceled, 0, stats, writeErr, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		return
	}
	stats.DownstreamTerminal, stats.FlushState = "done", "ok"
	h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, requestStatus, 0, stats, nil, result.AttemptCount, result.ReasoningLevel)
	h.finalizeExecution(execution)
}

func (h *Handler) handleResponsesStream(w http.ResponseWriter, r *http.Request, execution Execution) {
	var upstream executor.StreamResult
	var err error
	if execution.UseNativeResponses {
		upstream, err = h.Executor.ChatStreamProxyNativeResponsesPrepared(execution.Context, execution.Request, execution.NativeRequest, execution.Route)
	} else {
		upstream, err = h.Executor.ChatStreamProxyPrepared(execution.Context, execution.Request, nil, execution.Route)
	}
	defer h.refreshQuotaAfterUse(upstream.PoolAccountID, upstream.CooldownModel, upstream.AggregateFEFO)
	if err != nil {
		h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusError, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
		h.finalizeExecution(execution)
		writeChatHTTPError(w, err)
		return
	}
	defer upstream.Response.Body.Close()
	h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusStreaming, upstream.TTFBMs, nil, nil, upstream.AttemptCount, upstream.ReasoningLevel)
	setCompatibilityStreamHeaders(w, upstream.AccountID, firstNonEmpty(upstream.Provider, execution.ProviderFilter))
	w.WriteHeader(http.StatusOK)
	if flushErr := flushResponse(w); flushErr != nil {
		stats := StreamRelayStats{DownstreamTerminal: "error", FlushState: "error"}
		h.Executor.FinishStream(execution.Context, upstream, executor.ClientDisconnectError(flushErr))
		h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusCanceled, upstream.TTFBMs, &stats, flushErr, upstream.AttemptCount, upstream.ReasoningLevel)
		h.finalizeExecution(execution)
		return
	}
	writer := compatibilityStreamWriter(w)
	stats := StreamRelayStats{}
	var relayErr error
	if upstream.NativeResponses {
		// The upstream already speaks the Responses protocol: relay verbatim and
		// observe the terminal event for usage/finish accounting.
		stats, relayErr = RelayNativeResponsesStream(writer, upstream.Response.Body, execution.ResponseToolNames, execution.Route.Tooling)
	} else {
		stats, relayErr = RelayResponsesStream(writer, upstream.Response.Body, execution.RequestID, firstNonEmpty(execution.PublicModel, execution.Request.Model), execution.ResponseToolNames, execution.Route.Tooling)
	}
	stats.RequestState = upstream.RequestState
	status := streamLogStatus(relayErr, stats, r.Context().Err() != nil)
	if relayErr == nil {
		status = responsesRequestStatus(stats.FinishReason)
	}
	h.recordStreamDiagnostic(execution.RequestID, upstream.Response, execution.Started, stats, relayErr, r.Context().Err())
	ttfb := streamTTFB(execution.Started, upstream.TTFBMs, stats)
	logErr := relayErr
	switch status {
	case accounts.RequestStatusCanceled:
		logErr = context.Canceled
	case accounts.RequestStatusOK:
		logErr = nil
	}
	h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, status, ttfb, &stats, logErr, upstream.AttemptCount, upstream.ReasoningLevel)
	h.finishRelayedStream(execution.Context, upstream, relayErr)
	// When the relay already wrote its structured failure terminal, appending
	// another error event would duplicate it.
	if relayErr != nil && !IsStreamClientDisconnect(relayErr) && stats.DownstreamTerminal != "error" {
		_ = writeResponsesStreamError(writer, relayErr)
	}
}

func restoreNativeResponseJSON(raw json.RawMessage, names map[string]translate.ResponseToolName) []byte {
	if len(names) == 0 {
		return raw
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return raw
	}
	translate.RestoreResponseToolNames(value, names)
	encoded, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return encoded
}

type responsesTerminal struct {
	status            string
	event             string
	incompleteDetails map[string]any
}

func responsesTerminalForFinishReason(finishReason string) responsesTerminal {
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "length", "max_tokens", "max_output_tokens":
		return responsesTerminal{
			status: "incomplete",
			event:  "response.incomplete",
			incompleteDetails: map[string]any{
				"reason": "max_output_tokens",
			},
		}
	case "refusal", "content_filter":
		return responsesTerminal{
			status: "incomplete",
			event:  "response.incomplete",
			incompleteDetails: map[string]any{
				"reason": "content_filter",
			},
		}
	case "model_context_window_exceeded", "context_window_exceeded":
		return responsesTerminal{
			status: "incomplete",
			event:  "response.incomplete",
			incompleteDetails: map[string]any{
				"reason": "model_context_window_exceeded",
			},
		}
	default:
		return responsesTerminal{status: "completed", event: "response.completed"}
	}
}

func responsesRequestStatus(finishReason string) string {
	if responsesTerminalForFinishReason(finishReason).status == "incomplete" {
		return accounts.RequestStatusIncomplete
	}
	return accounts.RequestStatusOK
}

// canonicalResponsesResponse renders a non-stream Responses body from the
// canonical turn result. The wire shape stays compatible with the historical
// gateway builder, but text and function-call items come from
// toolcall.RenderResponsesItems rather than being assembled independently.
func canonicalResponsesResponse(
	requestID, model string, turn toolcall.TurnResult,
	promptTokens, completionTokens int, finishReason string,
	cacheReadTokens, cacheWriteTokens, cachedTokens, reasoningTokens *int,
) (map[string]any, error) {
	items, err := toolcall.RenderResponsesItems(turn)
	if err != nil {
		return nil, err
	}
	output := make([]any, 0, 2+len(items))
	if turn.Reasoning != "" {
		output = append(output, map[string]any{"id": "rs_" + requestID, "type": "reasoning", "status": "completed", "summary": []any{map[string]any{"type": "summary_text", "text": turn.Reasoning}}})
	}
	callIndex := 0
	for _, item := range items {
		switch item.Type {
		case "message":
			content := make([]any, 0, len(item.Content))
			for _, block := range item.Content {
				content = append(content, map[string]any{"type": "output_text", "text": block.Text, "annotations": []any{}})
			}
			output = append(output, map[string]any{
				"id": "msg_" + requestID, "type": "message", "status": "completed", "role": "assistant",
				"content": content,
			})
		case "function_call":
			output = append(output, proxyToolCallItem(requestID, callIndex, proxyToolCall{
				ID: item.CallID, Name: item.Name, Arguments: item.Arguments,
			}))
			callIndex++
		}
	}
	if len(items) == 0 {
		output = append(output, map[string]any{
			"id": "msg_" + requestID, "type": "message", "status": "completed", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": "", "annotations": []any{}}},
		})
	}
	terminal := responsesTerminalForFinishReason(finishReason)
	response := map[string]any{
		"id": "resp_" + requestID, "object": "response", "created_at": time.Now().Unix(), "status": terminal.status, "model": model,
		"output": output,
		"usage":  responsesUsage(promptTokens, completionTokens, cacheReadTokens, cacheWriteTokens, cachedTokens, reasoningTokens),
	}
	if terminal.incompleteDetails != nil {
		response["incomplete_details"] = terminal.incompleteDetails
	}
	return response, nil
}

func responsesResponse(
	requestID, model, content, reasoning string,
	toolCalls []proxyToolCall,
	promptTokens, completionTokens int,
	finishReason string,
	cacheReadTokens, cacheWriteTokens, cachedTokens, reasoningTokens *int,
) map[string]any {
	terminal := responsesTerminalForFinishReason(finishReason)
	response := map[string]any{
		"id": "resp_" + requestID, "object": "response", "created_at": time.Now().Unix(), "status": terminal.status, "model": model,
		"output": responsesOutputItems(requestID, content, reasoning, toolCalls),
		"usage":  responsesUsage(promptTokens, completionTokens, cacheReadTokens, cacheWriteTokens, cachedTokens, reasoningTokens),
	}
	if terminal.incompleteDetails != nil {
		response["incomplete_details"] = terminal.incompleteDetails
	}
	return response
}

func responsesOutputItems(requestID, content, reasoning string, toolCalls []proxyToolCall) []any {
	items := make([]any, 0, 2+len(toolCalls))
	if reasoning != "" {
		items = append(items, map[string]any{"id": "rs_" + requestID, "type": "reasoning", "status": "completed", "summary": []any{map[string]any{"type": "summary_text", "text": reasoning}}})
	}
	if content != "" || len(toolCalls) == 0 {
		items = append(items, map[string]any{
			"id": "msg_" + requestID, "type": "message", "status": "completed", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": content, "annotations": []any{}}},
		})
	}
	for callIndex, call := range toolCalls {
		items = append(items, proxyToolCallItem(requestID, callIndex, call))
	}
	return items
}

func responseFunctionCallItem(requestID string, callIndex int, call proxyToolCall) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("fc_%s_%d", requestID, callIndex), "type": "function_call", "status": "completed",
		"call_id": call.ID, "name": call.Name, "arguments": call.Arguments,
	}
}

func responsesUsage(promptTokens, completionTokens int, cacheReadTokens, cacheWriteTokens, cachedTokens, reasoningTokens *int) map[string]any {
	usage := map[string]any{"input_tokens": promptTokens, "output_tokens": completionTokens, "total_tokens": promptTokens + completionTokens}
	if cacheReadTokens == nil {
		cacheReadTokens = cachedTokens
	}
	details := map[string]any{}
	if cacheReadTokens != nil {
		details["cached_tokens"] = *cacheReadTokens
	}
	if cacheWriteTokens != nil {
		details["cache_write_tokens"] = *cacheWriteTokens
	}
	if len(details) > 0 {
		usage["input_tokens_details"] = details
	}
	if reasoningTokens != nil {
		usage["output_tokens_details"] = map[string]any{"reasoning_tokens": *reasoningTokens}
	}
	return usage
}
