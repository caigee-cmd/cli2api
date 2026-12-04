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
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func (h *Handler) HandleAnthropicMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAnthropicError(w, http.StatusMethodNotAllowed, "invalid_request_error", "POST only")
		return
	}
	var source translate.AnthropicMessagesRequest
	body := decodeRequestBody(w, r, maxChatRequestBytes, maxChatRequestBytes)
	defer body.Close()
	if body.err != nil {
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request_error", body.err.Error())
		writeAnthropicRequestBodyError(w, body.err)
		return
	}
	rawBody, readErr := readConversationBody(body, maxChatRequestBytes)
	if readErr != nil {
		if isRequestBodyTooLarge(readErr) {
			h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "request_too_large", readErr.Error())
			writeAnthropicRequestBodyError(w, readErr)
			return
		}
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request_error", readErr.Error())
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", readErr.Error())
		return
	}
	rectified := rawBody
	var rectify translate.RectifyResult
	if thinkingRectifierOn() && shouldRectifyAnthropicRequest(rawBody) {
		var rectifyErr error
		rectified, rectify, rectifyErr = translate.RectifyAnthropicRequest(rawBody)
		if rectifyErr != nil {
			h.recordEntryRejection(r, source.Model, accounts.KindInvalidRequest, "invalid_request_error", rectifyErr.Error())
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", rectifyErr.Error())
			return
		}
		if rectify.Applied {
			w.Header().Set("X-CLI2API-Rectified", rectifySummary(rectify))
		}
	}
	if err := json.Unmarshal(rectified, &source); err != nil {
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request_error", err.Error())
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if id := conversationIDFromRequest(r, rawBody); id != "" {
		r = r.WithContext(WithConversationID(r.Context(), id))
	}
	request, err := translate.TranslateAnthropicMessages(source)
	if err != nil {
		h.recordEntryRejection(r, source.Model, accounts.KindInvalidRequest, "invalid_request_error", err.Error())
		writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	reserveKey, releaseKey := h.keySlotHooks(r)
	defer releaseKey()
	execution, err := h.prepareCompatibilityExecution(r, request, reserveKey)
	if err != nil {
		h.recordPrepareRejection(r, source.Model, err)
		writeAnthropicCompatibilityError(w, err)
		return
	}
	w.Header().Set("X-Request-Id", execution.RequestID)
	if execution.Request.Stream {
		h.handleAnthropicMessagesStream(w, r, execution)
		return
	}
	result, err := h.Executor.ChatNonStreamPrepared(execution.Context, execution.Request, execution.Route)
	defer h.refreshQuotaAfterUse(result.PoolAccountID, result.CooldownModel, result.AggregateFEFO)
	if err != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, nil, err, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		writeAnthropicCompatibilityError(w, err)
		return
	}
	turn, canonicalErr := canonicalNonStreamTurn(execution.Route.Tooling, result)
	if canonicalErr != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, nil, canonicalErr, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		writeToolCallResultError(w, canonicalErr)
		return
	}
	stats := &StreamRelayStats{
		PromptTokens: ptrInt(result.PromptTokens), CompletionTokens: ptrInt(result.CompletionTokens),
		CacheReadTokens: result.CacheReadTokens, CacheWriteTokens: result.CacheWriteTokens,
		CachedTokens: result.CachedTokens, UsageSource: result.UsageSource, Credits: result.Credits,
		ConsumedCredits: result.ConsumedCredits, Model: result.Model,
		UpstreamTerminal: "done", RequestState: "sent",
	}
	response, renderErr := anthropicCanonicalMessageResponse(execution.RequestID, firstNonEmpty(result.Model, execution.PublicModel), turn, result.PromptTokens, result.CompletionTokens, result.CacheReadTokens, result.CacheWriteTokens)
	if renderErr != nil {
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusError, 0, stats, renderErr, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		writeToolCallResultError(w, renderErr)
		return
	}
	if writeErr := writeJSONResult(w, http.StatusOK, response); writeErr != nil {
		stats.DownstreamTerminal, stats.FlushState = "error", "error"
		h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusCanceled, 0, stats, writeErr, result.AttemptCount, result.ReasoningLevel)
		h.finalizeExecution(execution)
		return
	}
	stats.DownstreamTerminal, stats.FlushState = "done", "ok"
	h.finishCompatibility(execution, result.AccountID, result.Provider, result.Routing, accounts.RequestStatusOK, 0, stats, nil, result.AttemptCount, result.ReasoningLevel)
	h.finalizeExecution(execution)
}

func (h *Handler) handleAnthropicMessagesStream(w http.ResponseWriter, r *http.Request, execution Execution) {
	upstream, err := h.Executor.ChatStreamProxyPrepared(execution.Context, execution.Request, nil, execution.Route)
	defer h.refreshQuotaAfterUse(upstream.PoolAccountID, upstream.CooldownModel, upstream.AggregateFEFO)
	if err != nil {
		h.finishCompatibility(execution, upstream.AccountID, upstream.Provider, upstream.Routing, accounts.RequestStatusError, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
		h.finalizeExecution(execution)
		writeAnthropicCompatibilityError(w, err)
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
	stats, relayErr := RelayAnthropicStream(writer, upstream.Response.Body, execution.RequestID, firstNonEmpty(execution.PublicModel, execution.Request.Model), execution.Route.Tooling)
	stats.RequestState = upstream.RequestState
	status := streamLogStatus(relayErr, stats, r.Context().Err() != nil)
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
	if relayErr != nil && !IsStreamClientDisconnect(relayErr) && stats.DownstreamTerminal != "error" {
		_ = writeAnthropicStreamError(writer, relayErr)
	}
}

func writeAnthropicCompatibilityError(w http.ResponseWriter, err error) {
	if errors.Is(err, errKeyConcurrencyLimited) {
		writeAnthropicKeyConcurrencyLimited(w)
		return
	}
	var requestErr *chatHTTPError
	if errors.As(err, &requestErr) {
		writeAnthropicError(w, requestErr.Status, anthropicErrorTypeForStatus(requestErr.Status), executor.PublicErrorMessage(executor.Classified{
			Kind: accounts.KindInvalidRequest, Status: requestErr.Status, Message: requestErr.Message,
		}))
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
	writeAnthropicError(w, classified.Status, anthropicErrorType(classified.Kind), executor.PublicErrorMessage(classified))
}

func anthropicErrorTypeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		if status >= 500 {
			return "api_error"
		}
		return "invalid_request_error"
	}
}

func writeAnthropicError(w http.ResponseWriter, status int, errorType, message string) {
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
func shouldRectifyAnthropicRequest(raw []byte) bool {
	var body struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return true
	}
	switch executor.ProviderPrefix(body.Model) {
	case "codex", "kiro", "meta", "muse":
		return false
	default:
		return true
	}
}

func anthropicCanonicalMessageResponse(requestID, model string, turn toolcall.TurnResult, promptTokens, completionTokens int, cacheReadTokens, cacheWriteTokens *int) (map[string]any, error) {
	canonicalBlocks, err := toolcall.RenderMessagesBlocks(turn)
	if err != nil {
		return nil, err
	}
	blocks := make([]any, 0, 2+len(canonicalBlocks))
	if turn.Reasoning != "" {
		blocks = append(blocks, map[string]any{"type": "thinking", "thinking": turn.Reasoning})
	}
	for _, block := range canonicalBlocks {
		switch block.Type {
		case "text":
			blocks = append(blocks, map[string]any{"type": "text", "text": block.Text})
		case "tool_use":
			input := block.Input
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			blocks = append(blocks, map[string]any{"type": "tool_use", "id": block.ID, "name": block.Name, "input": input})
		}
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}
	finishReason := toolcall.RenderChat(turn).FinishReason
	return map[string]any{
		"id": "msg_" + requestID, "type": "message", "role": "assistant", "model": model,
		"content": blocks, "stop_reason": anthropicStopReason(finishReason, canonicalProxyToolCalls(turn)), "stop_sequence": nil,
		"usage": anthropicUsage(promptTokens, completionTokens, cacheReadTokens, cacheWriteTokens),
	}, nil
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
		var input json.RawMessage
		if call.Arguments == "" {
			input = json.RawMessage(`{}`)
		} else {
			input = json.RawMessage(call.Arguments)
		}
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": input})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}
	usage := anthropicUsage(promptTokens, completionTokens, cacheReadTokens, cacheWriteTokens)
	return map[string]any{
		"id": "msg_" + requestID, "type": "message", "role": "assistant", "model": model,
		"content": blocks, "stop_reason": anthropicStopReason(finishReason, toolCalls), "stop_sequence": nil,
		"usage": usage,
	}
}

func saturatingSubInt(value, subtract int) int {
	if subtract <= 0 {
		return value
	}
	if value <= subtract {
		return 0
	}
	return value - subtract
}

func anthropicStopReason(finishReason string, toolCalls []proxyToolCall) string {
	if len(toolCalls) > 0 || finishReason == "tool_calls" {
		return "tool_use"
	}
	if finishReason == "length" {
		return "max_tokens"
	}
	return "end_turn"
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
