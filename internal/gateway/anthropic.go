package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func (h *Handler) HandleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST, OPTIONS")
		writeAnthropicError(w, http.StatusMethodNotAllowed, "invalid_request_error", "POST only")
		return
	}
	h.noteRequest()
	timing, r := ensureRequestTiming(r)
	body := decodeRequestBody(w, r, h.maxRequestBodyBytes(), h.maxInflatedBodyBytes())
	defer body.Close()
	if body.err != nil {
		writeAnthropicRequestBodyError(w, body.err)
		return
	}
	rawBody, readErr := readConversationBody(body, h.maxInflatedBodyBytes())
	if readErr != nil {
		if isRequestBodyTooLarge(readErr) {
			writeAnthropicRequestBodyError(w, readErr)
			return
		}
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", readErr.Error())
		return
	}
	envelope, err := translate.ParseMessagesEnvelope(rawBody)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	source := envelope.Request
	sessionHints := envelope.Session
	rectified := rawBody
	var rectify translate.RectifyResult
	if thinkingRectifierOn() && shouldRectifyAnthropicModel(source.Model) {
		var rectifyErr error
		rectified, rectify, rectifyErr = translate.RectifyAnthropicRequest(rawBody)
		if rectifyErr != nil {
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", rectifyErr.Error())
			return
		}
		if rectify.Applied {
			w.Header().Set("X-CLI2API-Rectified", rectifySummary(rectify))
			envelope, err = translate.ParseMessagesEnvelope(rectified)
			if err != nil {
				writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
				return
			}
			source = envelope.Request
		}
	}
	if id := conversationIDFromMessages(r, &sessionHints); id != "" {
		r = r.WithContext(WithConversationID(r.Context(), id))
	}
	request, err := translate.TranslateAnthropicMessages(source)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	timing.MarkParsed(time.Now().UTC())
	execution, err := h.PrepareCompatibilityExecution(r, request)
	if err != nil {
		writeAnthropicCompatibilityError(w, err)
		return
	}
	// Keep the client's exact Messages body for same-protocol adapters. A native
	// relay must not rebuild the message list from ChatRequest, which drops
	// cache_control, metadata, and unknown blocks — and it must not receive the
	// rectified copy either: Anthropic-wire upstreams (MiniMax Code, custom
	// Anthropic) require previous thinking blocks to be replayed verbatim so
	// prefix caches and tool-call chains stay intact. The rectified copy only
	// feeds the ChatRequest parsed for translated/OpenAI-compatible providers.
	execution.Context = executor.WithRawRequest(execution.Context, translate.ClientProtocolAnthropic, rawBody)
	releaseKey, ok := h.reserveKeySlot(r)
	if !ok {
		h.finishCompatibility(execution, "", execution.ProviderFilter, "", accounts.RequestStatusError, 0, nil, errKeyConcurrencyLimited, 0, "")
		writeAnthropicKeyConcurrencyLimited(w)
		return
	}
	defer releaseKey()
	w.Header().Set("X-Request-Id", execution.RequestID)
	if execution.Request.Stream {
		h.handleAnthropicMessagesStream(w, r, execution)
		return
	}
	result, err := h.Executor.ChatNonStream(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter)
	if err != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, result.ReasoningLevel)
		writeAnthropicCompatibilityError(w, err)
		return
	}
	stats := &StreamRelayStats{
		PromptTokens: ptrInt(result.PromptTokens), CompletionTokens: ptrInt(result.CompletionTokens),
		CacheReadTokens: result.CacheReadTokens, CacheWriteTokens: result.CacheWriteTokens,
		CachedTokens: result.CachedTokens, UsageSource: result.UsageSource, Credits: result.Credits,
		ConsumedCredits: result.ConsumedCredits, Model: result.Model,
	}
	if len(result.NativeAnthropicJSON) > 0 {
		// A native Messages reply is relayed as-is; read its usage so request
		// logs and cache-hit metrics are not zero for non-stream calls.
		if prompt, completion, cacheRead, cacheWrite, ok := nativeAnthropicUsage(result.NativeAnthropicJSON); ok {
			stats.PromptTokens = ptrInt(prompt)
			stats.CompletionTokens = ptrInt(completion)
			stats.CacheReadTokens = cacheRead
			stats.CacheWriteTokens = cacheWrite
			stats.CachedTokens = cacheRead
			stats.UsageSource = "native"
		}
	}
	h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusOK, 0, stats, nil, result.AttemptCount, result.ReasoningLevel)
	if len(result.NativeAnthropicJSON) > 0 {
		body := translate.RestoreAnthropicMessageToolNames(result.NativeAnthropicJSON, execution.ToolNames)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}
	toolCalls := decodeOpenAIToolCalls(result.ToolCalls)
	for i := range toolCalls {
		toolCalls[i].Name = translate.RestoreToolCallName(toolCalls[i].Name, execution.ToolNames)
	}
	writeJSON(w, http.StatusOK, anthropicMessageResponse(execution.RequestID, firstNonEmpty(result.Model, execution.PublicModel), result.Content, result.Reasoning, toolCalls, result.FinishReason, result.PromptTokens, result.CompletionTokens, result.CacheReadTokens, result.CacheWriteTokens))
}

func (h *Handler) handleAnthropicMessagesStream(w http.ResponseWriter, r *http.Request, execution Execution) {
	// Same early-commit heartbeat as /v1/chat/completions: keep proxies and
	// clients alive while ChatStreamProxy waits on the upstream head.
	routeHint := &executor.StreamRouteHint{}
	execution.Context = executor.WithStreamRouteHint(execution.Context, routeHint)
	setHeaders := func() {
		accountID, provider := routeHint.Get()
		setCompatibilityStreamHeaders(w, accountID, firstNonEmpty(provider, execution.ProviderFilter))
	}
	markCommitted := func() { routeHint.MarkHeadersCommitted() }
	heartbeat := newStreamHeartbeat(w)
	heartbeat.Arm(setHeaders, markCommitted)

	upstream, err := h.Executor.ChatStreamProxy(execution.Context, execution.Request, execution.Prefer, execution.ProviderFilter)
	if err != nil {
		if heartbeat.Abandon() {
			status := accounts.RequestStatusError
			if heartbeat.clientGone() != nil || r.Context().Err() != nil {
				status = accounts.RequestStatusCanceled
				err = context.Canceled
			}
			h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, status, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
			if status != accounts.RequestStatusCanceled {
				_ = writeAnthropicStreamError(w, err)
			}
			return
		}
		h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusError, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
		writeAnthropicCompatibilityError(w, err)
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
	writer := compatibilityStreamWriter(w)
	stats, relayErr := relayAnthropicClientStream(
		writer,
		upstream.Response.Body,
		execution.RequestID,
		firstNonEmpty(execution.PublicModel, execution.Request.Model),
		execution.ToolNames,
		upstream.NativeAnthropic,
		upstream.StreamFormat,
		upstream.UsageSource,
	)
	status := streamLogStatus(relayErr, stats.SawDone, r.Context().Err() != nil)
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
	if relayErr == nil {
		h.Executor.CommitSession(execution.Context, execution.Request, upstream.Routing, firstNonEmpty(upstream.PoolAccountID, upstream.AccountID))
		return
	}
	if !IsStreamClientDisconnect(relayErr) && stats.FinishReason != "error" {
		_ = writeAnthropicStreamError(writer, relayErr)
	}
	h.observeCompatibilityStreamFailure(r, execution, upstream, relayErr)
}

func writeAnthropicCompatibilityError(w http.ResponseWriter, err error) {
	var requestErr *chatHTTPError
	if errors.As(err, &requestErr) {
		setErrorSourceHeader(w, executor.CooldownSourceGateway)
		writeAnthropicError(w, requestErr.Status, "invalid_request_error", requestErr.Message)
		return
	}
	classified := ClassifyAPIError(err)
	if classified.RetryAfter > 0 {
		seconds := int(classified.RetryAfter / time.Second)
		if classified.RetryAfter%time.Second != 0 {
			seconds++
		}
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", fmt.Sprintf("%d", seconds))
	}
	setClassifiedErrorHeaders(w, classified)
	writeAnthropicError(w, classified.Status, anthropicErrorType(classified.Kind), classified.Message)
}

func writeAnthropicError(w http.ResponseWriter, status int, errorType, message string) {
	if w.Header().Get(ErrorSourceHeader) == "" {
		setErrorSourceHeader(w, executor.CooldownSourceGateway)
	}
	if status < 400 {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, map[string]any{"type": "error", "error": map[string]string{"type": errorType, "message": message}})
}

func anthropicErrorType(kind string) string {
	switch kind {
	case accounts.KindInvalidRequest, accounts.KindModelNotAvailable:
		return "invalid_request_error"
	case accounts.KindAuth:
		return "authentication_error"
	case accounts.KindRateLimit, accounts.KindQuota:
		return "rate_limit_error"
	default:
		return "api_error"
	}
}

// shouldRectifyAnthropicRequest keeps the legacy thinking rectifier for plain
// OpenAI-compatible upstreams. Providers with signed/encrypted reasoning
// envelopes (Codex, Kiro, Muse/Meta) need those blocks preserved for replay,
// so the gateway must not strip them before the adapter sees the request.
func shouldRectifyAnthropicModel(model string) bool {
	switch executor.ProviderPrefix(model) {
	case "codex", "kiro", "meta", "muse":
		return false
	default:
		return true
	}
}

func anthropicMessageResponse(requestID, model, content, reasoning string, toolCalls []proxyToolCall, finishReason string, promptTokens, completionTokens int, cacheReadTokens, cacheWriteTokens *int) map[string]any {
	blocks := make([]any, 0, 2+len(toolCalls))
	if reasoning != "" {
		blocks = append(blocks, map[string]any{"type": "thinking", "thinking": reasoning})
	}
	if content != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": content})
	}
	for _, call := range toolCalls {
		arguments, _ := translate.NormalizeToolCallArguments(call.Arguments)
		input := json.RawMessage(arguments)
		if !json.Valid(input) {
			input = json.RawMessage(`{}`)
		}
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": input})
	}
	// Pass-through: omit invented empty text blocks when the turn has no
	// content, reasoning, or tool calls. Empty content[] stays empty.
	usage := anthropicUsage(promptTokens, completionTokens, cacheReadTokens, cacheWriteTokens)
	return map[string]any{
		"id": "msg_" + requestID, "type": "message", "role": "assistant", "model": model,
		"content": blocks, "stop_reason": anthropicStopReason(finishReason, toolCalls), "stop_sequence": nil,
		"usage": usage,
	}
}

// anthropicStopReason maps an OpenAI finish_reason. Pass-through: omit invents
// neither end_turn nor tool_use when finish_reason is empty and there are no
// tool calls (null stop_reason instead of inventing a completed turn).
func anthropicStopReason(finishReason string, toolCalls []proxyToolCall) any {
	if len(toolCalls) > 0 || finishReason == "tool_calls" {
		return "tool_use"
	}
	if strings.TrimSpace(finishReason) == "" {
		return nil
	}
	return translate.MapOpenAIFinishToAnthropic(finishReason, false)
}

// rectifySummary is a bounded, non-sensitive diagnostic header. It never
// includes message content or signatures.
func rectifySummary(result translate.RectifyResult) string {
	parts := make([]string, 0, 4)
	if result.RemovedThinkingBlocks > 0 {
		parts = append(parts, fmt.Sprintf("thinking=%d", result.RemovedThinkingBlocks))
	}
	if result.RemovedRedactedThinkingBlocks > 0 {
		parts = append(parts, fmt.Sprintf("redacted=%d", result.RemovedRedactedThinkingBlocks))
	}
	if result.RemovedSignatureFields > 0 {
		parts = append(parts, fmt.Sprintf("signature=%d", result.RemovedSignatureFields))
	}
	if result.RemovedTopLevelThinking {
		parts = append(parts, "top-level=1")
	}
	return strings.Join(parts, ",")
}

// thinkingRectifierOn mirrors cc-switch's configurable rectifier. Default on:
// OpenAI-compatible upstreams have no signature validation, so historical
// Anthropic thinking signatures are always invalid there.
func thinkingRectifierOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLI2API_THINKING_RECTIFIER"))) {
	case "0", "false", "off", "no":
		return false
	default:
		return true
	}
}
