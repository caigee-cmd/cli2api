package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// maxChatRequestBytes bounds an inbound /v1/chat/completions or /v1/messages
// body. Chat requests carry the full message history, so this stays generous
// (64 MiB, same as translate.MaxNativeRequestBytes) — it exists to stop a
// pathological body from pinning unbounded memory, not to constrain prompts.
const maxChatRequestBytes = 64 << 20

func (h *Handler) HandleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method_not_allowed", "POST only")
		return
	}
	var req translate.ChatRequest
	body := decodeRequestBody(w, r, maxChatRequestBytes, maxChatRequestBytes)
	defer body.Close()
	if body.err != nil {
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request", body.err.Error())
		writeRequestBodyError(w, body.err)
		return
	}
	rawBody, readErr := readConversationBody(body, maxChatRequestBytes)
	if readErr != nil {
		if isRequestBodyTooLarge(readErr) {
			h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "request_too_large", readErr.Error())
			writeRequestBodyError(w, readErr)
			return
		}
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request", readErr.Error())
		writeErr(w, http.StatusBadRequest, "invalid_request", readErr.Error())
		return
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		h.recordEntryRejection(r, "", accounts.KindInvalidRequest, "invalid_request", err.Error())
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if id := conversationIDFromRequest(r, rawBody); id != "" {
		r = r.WithContext(WithConversationID(r.Context(), id))
	}
	if len(req.Messages) == 0 {
		h.recordEntryRejection(r, req.Model, accounts.KindInvalidRequest, "invalid_request", "messages required")
		writeErr(w, http.StatusBadRequest, "invalid_request", "messages required")
		return
	}
	if err := translate.ValidateChatRequest(&req); err != nil {
		h.recordEntryRejection(r, req.Model, accounts.KindInvalidRequest, "invalid_request", err.Error())
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	reserveKey, releaseKey := h.keySlotHooks(r)
	defer releaseKey()
	execution, err := h.prepareExecution(r, req, nil, reserveKey)
	if err != nil {
		h.recordPrepareRejection(r, req.Model, err)
		writeChatHTTPError(w, err)
		return
	}
	req = execution.Request
	publicModel := execution.PublicModel
	providerFilter := execution.ProviderFilter
	requestID := execution.RequestID
	started := execution.Started
	ctx := execution.Context
	w.Header().Set("X-Request-Id", requestID)

	if req.Stream {
		applyStreamIdentityHeaders := func(accountID, provider string) {
			if accountID != "" {
				w.Header().Set("X-Qoder-Account", accountID)
				w.Header().Set("X-CLI2API-Account", accountID)
			}
			if provider != "" {
				w.Header().Set("X-CLI2API-Provider", provider)
			}
		}

		// The heartbeat can commit before an upstream stream is accepted.
		// The selected account and provider can still change on failover, so
		// only the handler may add identity headers from the accepted result.
		setStreamHeaders := func() {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.Header().Set("X-Accel-Buffering", "no")
		}

		// Start heartbeating before blocking on the upstream head. Silence
		// while waiting for that head (or a long prefill) is what turns a
		// healthy turn into an aborted connection; the request body has
		// already been read by this point.
		heartbeat := newStreamHeartbeat(w)
		heartbeat.Arm(setStreamHeaders)

		upstream, err := h.Executor.ChatStreamProxyPrepared(ctx, req, nil, execution.Route)
		defer h.refreshQuotaAfterUse(upstream.PoolAccountID, upstream.CooldownModel, upstream.AggregateFEFO)
		if err != nil {
			if heartbeat.Abandon() {
				// The headers are already on the wire, so the only channel left
				// is an in-stream error event. Report it the same way a
				// mid-stream failure is reported.
				status := accounts.RequestStatusError
				if heartbeat.clientGone() != nil || r.Context().Err() != nil {
					status = accounts.RequestStatusCanceled
					err = context.Canceled
				}
				h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, status, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
				if requestID != "" && h.Recorder != nil {
					h.Recorder.Finalize(requestID)
				}
				if status != accounts.RequestStatusCanceled {
					writeStructuredStreamError(w, err)
				}
				return
			}
			h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, accounts.RequestStatusError, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
			if requestID != "" && h.Recorder != nil {
				h.Recorder.Finalize(requestID)
			}
			WriteClassifiedErr(w, err)
			return
		}
		committed := heartbeat.Adopt()
		defer upstream.Response.Body.Close()
		if heartbeat.clientGone() != nil || r.Context().Err() != nil {
			// The client left during the heartbeat wait. Do not record this
			// as a normal stream open; the headers may already be on the
			// wire, but no upstream tokens were relayed. There is no stream
			// outcome to apply to account health; only cancel the attempt.
			h.Executor.FinishStream(ctx, upstream, context.Canceled)
			h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, accounts.RequestStatusCanceled, upstream.TTFBMs, nil, context.Canceled, upstream.AttemptCount, upstream.ReasoningLevel)
			if requestID != "" && h.Recorder != nil {
				h.Recorder.Finalize(requestID)
			}
			return
		}
		h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, accounts.RequestStatusStreaming, upstream.TTFBMs, nil, nil, upstream.AttemptCount, upstream.ReasoningLevel)
		if !committed {
			setStreamHeaders()
			applyStreamIdentityHeaders(upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter))
			w.WriteHeader(http.StatusOK)
			if flushErr := flushResponse(w); flushErr != nil {
				// Headers were committed but even the empty stream preamble could
				// not be flushed: the client is gone, not the upstream.
				h.Executor.FinishStream(ctx, upstream, executor.ClientDisconnectError(flushErr))
				h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, accounts.RequestStatusCanceled, upstream.TTFBMs, &StreamRelayStats{DownstreamTerminal: "error", FlushState: "error"}, flushErr, upstream.AttemptCount, upstream.ReasoningLevel)
				if requestID != "" && h.Recorder != nil {
					h.Recorder.Finalize(requestID)
				}
				return
			}
		}
		stats, relayErr := RelayOpenAIStream(w, upstream.Response.Body, execution.Route.Tooling)
		stats.RequestState = upstream.RequestState
		status := streamLogStatus(relayErr, stats, r.Context().Err() != nil)
		h.recordStreamDiagnostic(requestID, upstream.Response, started, stats, relayErr, r.Context().Err())
		ttfb := upstream.TTFBMs
		if stats.FirstTokenAt != nil {
			ttfb = int(stats.FirstTokenAt.Sub(started).Milliseconds())
			if ttfb < 1 {
				ttfb = 1
			}
		}
		logErr := relayErr
		switch status {
		case accounts.RequestStatusCanceled:
			logErr = context.Canceled
		case accounts.RequestStatusOK:
			logErr = nil
		}
		h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, status, ttfb, &stats, logErr, upstream.AttemptCount, upstream.ReasoningLevel)
		h.finishRelayedStream(ctx, upstream, relayErr)
		if relayErr != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}

	res, err := h.Executor.ChatNonStreamPrepared(ctx, req, execution.Route)
	defer h.refreshQuotaAfterUse(res.PoolAccountID, res.CooldownModel, res.AggregateFEFO)
	if err != nil {
		h.finishRequestLog(requestID, started, req, publicModel, res.AccountID, firstNonEmpty(res.Provider, providerFilter), res.Routing, accounts.RequestStatusError, 0, nil, err, res.AttemptCount, res.ReasoningLevel)
		WriteClassifiedErr(w, err)
		return
	}
	if publicModel != "" {
		res.Model = publicModel
	}
	turn, canonicalErr := canonicalNonStreamTurn(execution.Route.Tooling, res)
	if canonicalErr != nil {
		h.finishRequestLog(requestID, started, req, publicModel, res.AccountID, firstNonEmpty(res.Provider, providerFilter), res.Routing, accounts.RequestStatusError, 0, nil, canonicalErr, res.AttemptCount, res.ReasoningLevel)
		writeToolCallResultError(w, canonicalErr)
		return
	}
	stats := &StreamRelayStats{
		PromptTokens: ptrInt(res.PromptTokens), CompletionTokens: ptrInt(res.CompletionTokens),
		CacheReadTokens: res.CacheReadTokens, CacheWriteTokens: res.CacheWriteTokens,
		CachedTokens: res.CachedTokens, UsageSource: res.UsageSource, Credits: res.Credits,
		ConsumedCredits: res.ConsumedCredits, Model: res.Model,
		UpstreamTerminal: "done", RequestState: "sent",
	}
	rendered := toolcall.RenderChat(turn)
	message := map[string]any{
		"role":    "assistant",
		"content": rendered.Text,
	}
	if rendered.Reasoning != "" {
		message["reasoning_content"] = rendered.Reasoning
	}
	if len(rendered.Calls) > 0 {
		message["tool_calls"] = canonicalChatToolCalls(rendered.Calls)
		if rendered.Text == "" {
			message["content"] = nil
		}
	}
	finishReason := rendered.FinishReason
	if res.AccountID != "" {
		w.Header().Set("X-Qoder-Account", res.AccountID)
		w.Header().Set("X-CLI2API-Account", res.AccountID)
	}
	if provider := firstNonEmpty(res.Provider, providerFilter); provider != "" {
		w.Header().Set("X-CLI2API-Provider", provider)
	}
	if writeErr := writeJSONResult(w, http.StatusOK, map[string]any{
		"id":      "chatcmpl-" + requestID,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   res.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       message,
			"finish_reason": finishReason,
		}},
		"usage": BuildChatUsage(res),
	}); writeErr != nil {
		stats.DownstreamTerminal, stats.FlushState = "error", "error"
		h.finishRequestLog(requestID, started, req, publicModel, res.AccountID, firstNonEmpty(res.Provider, providerFilter), res.Routing, accounts.RequestStatusCanceled, 0, stats, writeErr, res.AttemptCount, res.ReasoningLevel)
		return
	}
	stats.DownstreamTerminal, stats.FlushState = "done", "ok"
	h.finishRequestLog(requestID, started, req, publicModel, res.AccountID, firstNonEmpty(res.Provider, providerFilter), res.Routing, accounts.RequestStatusOK, 0, stats, nil, res.AttemptCount, res.ReasoningLevel)
}

func (h *Handler) finishRequestLog(requestID string, started time.Time, req translate.ChatRequest, publicModel, accountID, provider, routing, status string, ttfb int, stats *StreamRelayStats, err error, attemptCount int, resolvedReasoning string) {
	if h.Recorder == nil || requestID == "" {
		return
	}
	entry := accounts.RequestLog{
		ID:                 requestID,
		CreatedAt:          started,
		Stream:             req.Stream,
		Status:             status,
		RequestedModel:     firstNonEmpty(publicModel, req.Model),
		RequestedReasoning: executor.RequestedReasoningLevel(req),
		ResolvedReasoning:  resolvedReasoning,
		AccountID:          accountID,
		Provider:           provider,
		Routing:            routing,
		AttemptCount:       attemptCount,
	}
	if status != accounts.RequestStatusStarted && status != accounts.RequestStatusStreaming {
		finished := time.Now().UTC()
		latency := int(finished.Sub(started).Milliseconds())
		entry.FinishedAt = &finished
		entry.LatencyMs = &latency
	}
	if ttfb > 0 {
		entry.TTFBMs = &ttfb
	} else if !req.Stream && entry.LatencyMs != nil {
		entry.TTFBMs = entry.LatencyMs
	}
	if stats != nil {
		entry.UpstreamTerminal = stats.UpstreamTerminal
		entry.DownstreamTerminal = stats.DownstreamTerminal
		entry.FlushState = stats.FlushState
		entry.RequestState = stats.RequestState
		entry.PromptTokens = stats.PromptTokens
		entry.CompletionTokens = stats.CompletionTokens
		entry.CacheReadTokens = stats.CacheReadTokens
		entry.CacheWriteTokens = stats.CacheWriteTokens
		entry.UsageSource = stats.UsageSource
		consumed := stats.ConsumedCredits
		if consumed == nil {
			consumed = stats.Credits
		}
		entry.Credits = consumed
		if stats.Model != "" {
			entry.MappedModel = stats.Model
		}
	}
	deriveRelayQuality(started, stats)
	if err != nil {
		classified := ClassifyAPIError(err)
		entry.ErrorKind = classified.Kind
		entry.ErrorCode = classified.Code
		entry.ErrorMessage = classified.Message
		if entry.RequestState == "" {
			entry.RequestState = classified.RequestState
		}
	} else if entry.RequestState == "" && status == accounts.RequestStatusOK {
		// A buffered response proves the upstream request was sent; it does not
		// prove the downstream JSON write succeeded. Delivery remains a separate
		// fact and is not inferred from status.
		entry.RequestState = executor.RequestStateSent
	}
	h.Recorder.Finish(entry)
	if !req.Stream && requestID != "" {
		h.Recorder.Finalize(requestID)
	}
	logCacheDiagnostics(entry, routing)
	if stats != nil && entry.Credits != nil {
		h.Recorder.UsageDetail(accounts.RequestUsageDetail{
			RequestID: requestID,
			CreatedAt: started,
			Provider:  provider,
			Credit:    entry.Credits,
			Unit:      "credits",
		})
	}
}

func (h *Handler) recordStreamDiagnostic(requestID string, response *http.Response, started time.Time, stats StreamRelayStats, relayErr, contextErr error) {
	if h.Recorder == nil || requestID == "" {
		return
	}
	finished := time.Now().UTC()
	diagnostic := accounts.RequestStreamDiagnostic{
		RequestID:     requestID,
		CreatedAt:     started,
		FinishedAt:    &finished,
		SSEEventCount: stats.SSEEventCount,
		BytesRead:     stats.BytesRead,
		LastEvent:     stats.LastEvent,
		SawDone:       stats.SawDone,
	}
	if response != nil {
		status := response.StatusCode
		diagnostic.UpstreamStatus = &status
		if response.ContentLength >= 0 {
			contentLength := int(response.ContentLength)
			diagnostic.ContentLength = contentLength
		}
		diagnostic.UpstreamRequestID = firstNonEmpty(
			response.Header.Get("X-Request-ID"),
			response.Header.Get("X-Request-Id"),
			response.Header.Get("X-Upstream-Request-ID"),
		)
	}
	if contextErr != nil {
		diagnostic.ContextErr = contextErr.Error()
	}
	if relayErr != nil {
		diagnostic.RelayError = relayErr.Error()
	}
	switch {
	case IsStreamClientDisconnect(relayErr):
		diagnostic.CancellationSource = "client_disconnect"
	case contextErr != nil:
		diagnostic.CancellationSource = "request_context_canceled"
	case errors.Is(relayErr, context.DeadlineExceeded):
		diagnostic.CancellationSource = "request_timeout"
	case errors.Is(relayErr, context.Canceled):
		diagnostic.CancellationSource = "upstream_context_canceled"
	case relayErr != nil:
		diagnostic.CancellationSource = "upstream_stream_error"
	default:
		diagnostic.CancellationSource = "completed"
	}
	h.Recorder.StreamDiagnostic(diagnostic)
}

func ptrInt(value int) *int { return &value }

// logCacheDiagnostics mirrors qoder2api-hub's split between route-level session
// affinity and real upstream prompt-cache token hits. A bound session can still
// miss the cache; without both numbers an operator cannot tell which one broke.
// Opt-in so high-throughput gateways do not pay for per-request logging.
func logCacheDiagnostics(entry accounts.RequestLog, routing string) {
	if !affinityDebugOn() || entry.Status == accounts.RequestStatusStreaming {
		return
	}
	prompt, cache := 0, 0
	if entry.PromptTokens != nil {
		prompt = *entry.PromptTokens
	}
	if entry.CacheReadTokens != nil {
		cache = *entry.CacheReadTokens
	}
	hit := 0.0
	if prompt > 0 {
		hit = float64(cache) * 100 / float64(prompt)
	}
	log.Printf("cache diagnostics request_id=%q model=%q account=%q routing=%q affinity=%q prompt=%d cache_read=%d hit=%.1f%% ttfb_ms=%v status=%q",
		entry.ID, entry.RequestedModel, entry.AccountID, routing, affinityLabel(routing), prompt, cache, hit,
		optionalInt(entry.TTFBMs), entry.Status)
}

func affinityLabel(routing string) string {
	switch routing {
	case "sticky":
		return "memory-prefix"
	case "sticky_escape":
		return "escape"
	case "pin":
		return "pinned"
	default:
		return "random"
	}
}

func optionalInt(value *int) any {
	if value == nil {
		return "n/a"
	}
	return *value
}

func affinityDebugOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLI2API_AFFINITY_DEBUG"))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}
