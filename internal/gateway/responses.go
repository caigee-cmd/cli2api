package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func (h *Handler) HandleResponses(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, OPTIONS")
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	h.noteRequest()
	timing, r := ensureRequestTiming(r)
	r, releaseAdmission, admitted := h.beginRequestAdmission(w, r)
	if !admitted {
		return
	}
	defer releaseAdmission()
	maxBody := h.maxInflatedBodyBytes()
	bodyReader := decodeRequestBody(w, r, h.maxRequestBodyBytes(), maxBody)
	defer bodyReader.Close()
	body, err := bodyReader.readForParsing(r.Context(), maxBody)
	if err != nil {
		writeRequestBodyError(w, err)
		return
	}
	fields, mediaErr := inspectCompatibilityMedia(body, "responses")
	if mediaErr != nil {
		WriteCapabilityError(w, mediaErr)
		return
	}
	if id := conversationIDFromRequest(r, fields, len(body)); id != "" {
		r = r.WithContext(WithConversationID(r.Context(), id))
	}
	// Exclusive IR ingress: native validate + DecodeResponses overlay via Rebuild.
	native, err := translate.ParseResponses(body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	native, stateCtx, stateErr := h.resolveResponsesState(r, native)
	if stateErr != nil {
		WriteCapabilityError(w, stateErr)
		return
	}
	resolvedBody := native.Body()
	var translated translate.ResponsesTranslation
	compat, compatErr := native.Compat()
	if compatErr == nil {
		translated = compat
	}
	compatRequest := translate.ChatRequest{Model: native.Model(), Stream: native.Stream()}
	if compatErr == nil {
		compatRequest = translated.Chat
	}
	timing.MarkParsed(time.Now().UTC())
	execution, err := h.PrepareNativeResponsesExecution(r, native, compatRequest)
	if err != nil {
		WriteCapabilityError(w, err)
		return
	}
	execution.Context = executor.WithRawRequest(execution.Context, translate.ClientProtocolResponses, resolvedBody)
	execution.ResponseToolNames = translated.ToolNames
	if len(execution.ResponseToolNames) == 0 && execution.NativeRequest != nil {
		// Derive from the parsed members instead of asking for a copy of the
		// body and parsing that copy again.
		execution.ResponseToolNames = execution.NativeRequest.ToolNames()
	}
	// Inspect the ready set once. Prefer the selected tier's original wire;
	// don't let a bridge on a later seat override priority or a session pin.
	hints := h.Executor.ResponsesRouteHints(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter)
	execution.UseNativeResponses = hints.Native
	if hints.AnyBridge && (hints.Bridge && !hints.Chat || compatErr != nil) && !hints.Native {
		if _, convErr := translate.ResponsesToAnthropicMessagesRequest(resolvedBody, execution.PublicModel); convErr == nil {
			execution.UseNativeAnthropicBridge = true
			execution.NativeAnthropicRaw = resolvedBody
		} else if !hints.AnyNative && (compatErr != nil || !hints.AnyChat) {
			h.finishCompatibility(execution, "", execution.ProviderFilter, "", accounts.RequestStatusError, 0, nil, convErr, 0, "")
			WriteCapabilityError(w, convErr)
			return
		}
	}
	if !execution.UseNativeAnthropicBridge && (compatErr != nil || (hints.Bridge && !hints.Chat && hints.AnyNative)) {
		if !hints.AnyNative && !h.Executor.HasNativeResponsesRoute(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter) {
			err := errors.New("this Responses request requires a native Responses adapter")
			h.finishCompatibility(execution, "", execution.ProviderFilter, "", accounts.RequestStatusError, 0, nil, err, 0, "")
			writeErr(w, http.StatusBadRequest, "unsupported_request", err.Error())
			return
		}
		execution.RequireNativeResponses = true
		execution.UseNativeResponses = true
	}
	w.Header().Set("X-Request-Id", execution.RequestID)
	if execution.Request.Stream {
		h.handleResponsesStream(w, r, execution, stateCtx)
		return
	}
	if execution.UseNativeResponses || execution.UseNativeAnthropicBridge {
		var nativeResult executor.NativeResponseResult
		var err error
		switch {
		case execution.UseNativeAnthropicBridge:
			nativeResult, err = h.Executor.NativeAnthropicResponsesNonStream(execution.Context, execution.Request, execution.NativeAnthropicRaw, execution.Prefer, execution.ProviderFilter)
		case execution.RequireNativeResponses:
			nativeResult, err = h.Executor.NativeResponsesNonStreamOnly(execution.Context, execution.Request, execution.NativeRequest, execution.Prefer, execution.ProviderFilter)
		default:
			nativeResult, err = h.Executor.NativeResponsesNonStream(execution.Context, execution.Request, execution.NativeRequest, execution.Prefer, execution.ProviderFilter)
		}
		if err == nil && nativeResult.FinishReason != "error" {
			response := restoreNativeResponseJSON(nativeResult.Response, execution.ResponseToolNames)
			if stateCtx != nil && stateCtx.Store != nil {
				responseID, outputItems, parseErr := extractResponsesState(response)
				if parseErr == nil && responseID != "" {
					if saveErr := h.saveResponsesState(execution.Context, stateCtx, responseID, outputItems); saveErr != nil {
						h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusError, 0, nil, saveErr, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
						WriteCapabilityError(w, saveErr)
						return
					}
				}
			}
			h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, responsesRequestStatus(nativeResult.FinishReason), 0, &StreamRelayStats{
				PromptTokens: nativeResult.PromptTokens, CompletionTokens: nativeResult.OutputTokens, CachedTokens: nativeResult.CachedTokens,
				FinishReason: nativeResult.FinishReason,
			}, nil, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(response)
			return
		}
		if err == nil {
			err = fmt.Errorf("upstream Responses request failed")
		}
		// A translatable request may fall back to the translated chat non-stream
		// path when the picked account used chat transport. A request that
		// requires native Responses has no such fallback: its chat form is empty.
		if execution.RequireNativeResponses || execution.UseNativeAnthropicBridge || !errors.Is(err, providers.ErrUnsupported) {
			h.finishCompatibility(execution, nativeResult.AccountID, nativeResult.Provider, nativeResult.Routing, accounts.RequestStatusError, 0, nil, err, nativeResult.AttemptCount, nativeResult.ReasoningLevel)
			WriteCapabilityError(w, err)
			return
		}
	}
	result, err := h.Executor.ChatNonStream(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter)
	if err != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, result.ReasoningLevel)
		WriteCapabilityError(w, err)
		return
	}
	response := responsesResponse(
		execution.RequestID, firstNonEmpty(result.Model, execution.PublicModel), result.Content, result.Reasoning,
		decodeOpenAIToolCalls(result.ToolCalls), result.PromptTokens, result.CompletionTokens, result.FinishReason,
		result.CacheReadTokens, result.CacheWriteTokens, result.CachedTokens, nil,
	)
	translate.RestoreResponseToolNames(response, execution.ResponseToolNames)
	if stateCtx != nil && stateCtx.Store != nil {
		responseBytes, marshalErr := json.Marshal(response)
		if marshalErr == nil {
			responseID, outputItems, parseErr := extractResponsesState(responseBytes)
			if parseErr == nil && responseID != "" {
				if saveErr := h.saveResponsesState(execution.Context, stateCtx, responseID, outputItems); saveErr != nil {
					h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, nil, saveErr, result.AttemptCount, result.ReasoningLevel)
					WriteCapabilityError(w, saveErr)
					return
				}
			}
		}
	}
	requestStatus := responsesRequestStatus(result.FinishReason)
	h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, requestStatus, 0, &StreamRelayStats{
		PromptTokens: ptrInt(result.PromptTokens), CompletionTokens: ptrInt(result.CompletionTokens),
		CacheReadTokens: result.CacheReadTokens, CacheWriteTokens: result.CacheWriteTokens,
		CachedTokens: result.CachedTokens, UsageSource: result.UsageSource, Credits: result.Credits,
		ConsumedCredits: result.ConsumedCredits, Model: result.Model, FinishReason: result.FinishReason,
	}, nil, result.AttemptCount, result.ReasoningLevel)
	writeJSON(w, http.StatusOK, response)
}

func (h *Handler) handleResponsesStream(w http.ResponseWriter, r *http.Request, execution Execution, stateCtx *responseStateContext) {
	routeHint := &executor.StreamRouteHint{}
	execution.Context = executor.WithStreamRouteHint(execution.Context, routeHint)
	setHeaders := func() {
		accountID, provider := routeHint.Get()
		setCompatibilityStreamHeaders(w, accountID, firstNonEmpty(provider, execution.ProviderFilter))
	}
	markCommitted := func() { routeHint.MarkHeadersCommitted() }
	heartbeat := newStreamHeartbeat(w)
	heartbeat.Arm(setHeaders, markCommitted)

	var upstream executor.StreamResult
	var err error
	switch {
	case execution.UseNativeAnthropicBridge:
		upstream, err = h.Executor.NativeAnthropicResponsesStream(execution.Context, execution.Request, execution.NativeAnthropicRaw, execution.Prefer, execution.ProviderFilter)
	case execution.RequireNativeResponses:
		upstream, err = h.Executor.ChatStreamProxyNativeOnly(execution.Context, execution.Request, execution.NativeRequest, execution.Prefer, execution.ProviderFilter)
	default:
		upstream, err = h.Executor.ChatStreamProxyNativeResponses(execution.Context, execution.Request, execution.NativeRequest, execution.Prefer, execution.ProviderFilter)
	}
	if err != nil {
		if heartbeat.Abandon() {
			status := accounts.RequestStatusError
			if heartbeat.clientGone() != nil || r.Context().Err() != nil {
				status = accounts.RequestStatusCanceled
				err = context.Canceled
			}
			h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, status, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
			if status != accounts.RequestStatusCanceled {
				_ = writeResponsesStreamError(w, err)
			}
			return
		}
		h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusError, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
		WriteCapabilityError(w, err)
		return
	}
	committed := heartbeat.Adopt()
	defer upstream.Response.Body.Close()
	if heartbeat.clientGone() != nil || r.Context().Err() != nil {
		h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusCanceled, upstream.TTFBMs, nil, context.Canceled, upstream.AttemptCount, upstream.ReasoningLevel)
		return
	}
	h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusStreaming, upstream.TTFBMs, nil, nil, upstream.AttemptCount, upstream.ReasoningLevel)
	if !committed {
		setCompatibilityStreamHeaders(w, upstream.AccountID, firstNonEmpty(upstream.Provider, execution.ProviderFilter))
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		markCommitted()
	}
	var capture *responseStateCaptureWriter
	var destination http.ResponseWriter = w
	if stateCtx != nil && stateCtx.Store != nil {
		capture = newResponseStateCaptureWriter(w)
		destination = capture
	}
	writer := compatibilityStreamWriter(destination)
	var stats StreamRelayStats
	var relayErr error
	if upstream.NativeResponses {
		// The upstream already speaks the Responses protocol: relay verbatim and
		// observe the terminal event for usage/finish accounting.
		stats, relayErr = RelayNativeResponsesStream(writer, upstream.Response.Body, execution.ResponseToolNames)
	} else {
		stats, relayErr = relayResponsesStreamWithSource(writer, upstream.Response.Body, execution.RequestID, firstNonEmpty(execution.PublicModel, execution.Request.Model), execution.ResponseToolNames, upstream.UsageSource)
	}
	completed := stats.SawDone || stats.FinishReason != ""
	status := streamLogStatus(relayErr, completed, r.Context().Err() != nil)
	if relayErr == nil {
		status = responsesRequestStatus(stats.FinishReason)
	}
	diagnosticErr := relayErr
	// A native upstream failure has already supplied its own terminal event.
	if relayErr != nil && !IsStreamClientDisconnect(relayErr) && !(upstream.NativeResponses && stats.FinishReason == "error") {
		if writeErr := writeResponsesStreamError(writer, relayErr); writeErr != nil {
			diagnosticErr = errors.Join(relayErr, writeErr)
		}
	}
	h.recordStreamDiagnostic(execution.RequestID, upstream, execution.Started, stats, diagnosticErr, r.Context().Err())
	ttfb := streamTTFB(execution.Started, upstream.TTFBMs, stats)
	logErr := relayErr
	switch status {
	case accounts.RequestStatusCanceled:
		logErr = context.Canceled
	case accounts.RequestStatusOK:
		logErr = nil
	}
	if relayErr == nil && capture != nil {
		responseID, outputItems, captureErr := capture.Result()
		if captureErr == nil {
			captureErr = h.saveResponsesState(execution.Context, stateCtx, responseID, outputItems)
		}
		if captureErr != nil {
			log.Printf("save streaming response state: %v", captureErr)
			status = accounts.RequestStatusError
			logErr = captureErr
		}
	}
	h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, status, ttfb, &stats, logErr, upstream.AttemptCount, upstream.ReasoningLevel)
	if relayErr == nil {
		h.Executor.CommitSession(execution.Context, execution.Request, upstream.Routing, firstNonEmpty(upstream.PoolAccountID, upstream.AccountID))
		return
	}
	h.observeCompatibilityStreamFailure(r, execution, upstream, relayErr)
}

func restoreNativeResponseJSON(raw json.RawMessage, names map[string]translate.ResponseToolName) []byte {
	needsTextCleanup := mightContainTextMarkup(string(raw))
	if len(names) == 0 && !needsTextCleanup {
		return raw
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return raw
	}
	changed := translate.RestoreResponseToolNames(value, names)
	if needsTextCleanup {
		response, _ := value.(map[string]any)
		changed = cleanResponsesOutput(response) || changed
	}
	if !changed {
		return raw
	}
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
	reason := incompleteFinishReason(finishReason)
	if reason == "" {
		return responsesTerminal{status: "completed", event: "response.completed"}
	}
	return responsesTerminal{
		status:            "incomplete",
		event:             "response.incomplete",
		incompleteDetails: map[string]any{"reason": reason},
	}
}

func incompleteFinishReason(finishReason string) string {
	switch strings.ToLower(strings.TrimSpace(finishReason)) {
	case "length", "max_tokens", "max_output_tokens":
		return "max_output_tokens"
	case "refusal", "content_filter":
		return "content_filter"
	case "model_context_window_exceeded", "context_window_exceeded":
		return "model_context_window_exceeded"
	default:
		return ""
	}
}

func responsesRequestStatus(finishReason string) string {
	if incompleteFinishReason(finishReason) != "" {
		return accounts.RequestStatusIncomplete
	}
	return accounts.RequestStatusOK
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
	content = stream.StripEmptyThinkingPrefix(content)
	items := make([]any, 0, 2+len(toolCalls))
	if strings.TrimSpace(reasoning) != "" {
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

func responsesOutputItemsWithRefusal(requestID, content, refusal, reasoning string, toolCalls []proxyToolCall) []any {
	items := responsesOutputItems(requestID, content, reasoning, toolCalls)
	messageIndex := -1
	for index, raw := range items {
		message, ok := raw.(map[string]any)
		if !ok || message["type"] != "message" {
			continue
		}
		messageIndex = index
		parts, _ := message["content"].([]any)
		if content == "" {
			parts = nil
		}
		message["content"] = append(parts, map[string]any{"type": "refusal", "refusal": refusal})
		break
	}
	if messageIndex >= 0 {
		return items
	}
	message := map[string]any{
		"id": "msg_" + requestID, "type": "message", "status": "completed", "role": "assistant",
		"content": []any{map[string]any{"type": "refusal", "refusal": refusal}},
	}
	if reasoning != "" {
		items = append(items, nil)
		copy(items[2:], items[1:])
		items[1] = message
		return items
	}
	return append([]any{message}, items...)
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
