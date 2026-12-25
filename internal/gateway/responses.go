package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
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
	if bodyReader.err != nil {
		writeRequestBodyError(w, bodyReader.err)
		return
	}
	body, err := io.ReadAll(io.LimitReader(bodyReader, maxBody+1))
	if err == nil {
		err = chargeRequestAnalysisBytes(r.Context(), int64(len(body)))
	}
	if err != nil {
		if isRequestBodyTooLarge(err) {
			writeRequestBodyError(w, err)
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if int64(len(body)) > maxBody {
		writeErr(w, http.StatusRequestEntityTooLarge, "invalid_request", "request body too large")
		return
	}
	if err := rejectUnsupportedMediaRequest(body, "responses"); err != nil {
		WriteCapabilityError(w, err)
		return
	}
	if id := conversationIDFromRequest(r, body); id != "" {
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
	releaseKey, ok := h.reserveKeySlot(r)
	if !ok {
		h.finishCompatibility(execution, "", execution.ProviderFilter, "", accounts.RequestStatusError, 0, nil, errKeyConcurrencyLimited, 0, "")
		writeKeyConcurrencyLimited(w)
		return
	}
	defer releaseKey()
	execution.ResponseToolNames = translated.ToolNames
	if len(execution.ResponseToolNames) == 0 && execution.NativeRequest != nil {
		// Derive from the parsed members instead of asking for a copy of the
		// body and parsing that copy again.
		execution.ResponseToolNames = execution.NativeRequest.ToolNames()
	}
	// Responses → Anthropic is a direct single-hop conversion. When an
	// Anthropic-native route is available, convert before routing and reject
	// any field that cannot survive the hop rather than falling back to chat.
	if h.Executor.HasNativeAnthropicRoute(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter) {
		// resolveResponsesState materialized previous_response_id
		// and conversation history into resolvedBody; the direct bridge now
		// sees a self-contained request.
		if _, convErr := translate.ResponsesToAnthropicMessagesRequest(resolvedBody, execution.PublicModel); convErr != nil {
			h.finishCompatibility(execution, "", execution.ProviderFilter, "", accounts.RequestStatusError, 0, nil, convErr, 0, "")
			WriteCapabilityError(w, convErr)
			return
		}
		execution.UseNativeAnthropicBridge = true
		execution.NativeAnthropicRaw = resolvedBody
	}
	// PreferNativeResponses is only a non-stream optimization hint for translatable
	// requests; native capability never narrows routing candidates there.
	if !execution.UseNativeAnthropicBridge {
		if compatErr != nil {
			if !h.Executor.HasNativeResponsesRoute(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter) {
				writeErr(w, http.StatusBadRequest, "unsupported_request", "this Responses request requires a native Responses adapter")
				return
			}
			execution.RequireNativeResponses = true
			execution.UseNativeResponses = true
		} else {
			execution.UseNativeResponses = h.Executor.PrefersNativeResponses(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter)
		}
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
	capture := newResponseStateCaptureWriter(w)
	writer := compatibilityStreamWriter(capture)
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
	h.recordStreamDiagnostic(execution.RequestID, upstream.Response, execution.Started, stats, relayErr, r.Context().Err())
	ttfb := streamTTFB(execution.Started, upstream.TTFBMs, stats)
	logErr := relayErr
	switch status {
	case accounts.RequestStatusCanceled:
		logErr = context.Canceled
	case accounts.RequestStatusOK:
		logErr = nil
	}
	if relayErr == nil && stateCtx != nil && stateCtx.Store != nil {
		responseID, outputItems, ok := capture.Result()
		if !ok {
			log.Printf("streaming response state capture overflow; refusing partial state save")
			status = accounts.RequestStatusError
			logErr = &chatHTTPError{Status: http.StatusRequestEntityTooLarge, Code: "response_state_too_large", Message: "response state capture overflow"}
		} else {
			responseID = firstNonEmpty(responseID, "resp_"+execution.RequestID)
			if saveErr := h.saveResponsesState(execution.Context, stateCtx, responseID, outputItems); saveErr != nil {
				log.Printf("save streaming response state: %v", saveErr)
				status = accounts.RequestStatusError
				logErr = saveErr
			}
		}
	}
	h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, status, ttfb, &stats, logErr, upstream.AttemptCount, upstream.ReasoningLevel)
	if relayErr == nil {
		h.Executor.CommitSession(execution.Context, execution.Request, upstream.Routing, firstNonEmpty(upstream.PoolAccountID, upstream.AccountID))
		return
	}
	// A native failure event was already relayed as the stream's terminal
	// frame. Appending a second error event would contradict it.
	if !IsStreamClientDisconnect(relayErr) && !(upstream.NativeResponses && stats.FinishReason == "error") {
		_ = writeResponsesStreamError(writer, relayErr)
	}
	h.observeCompatibilityStreamFailure(r, execution, upstream, relayErr)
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
	if !translate.RestoreResponseToolNames(value, names) {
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
