package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	corepolicy "github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// maxChatRequestBytes bounds an inbound /v1/chat/completions or /v1/messages
// body. Chat requests carry the full message history, so this stays generous
// (64 MiB, same as translate.MaxNativeRequestBytes) — it exists to stop a
// pathological body from pinning unbounded memory, not to constrain prompts.
const maxChatRequestBytes = corepolicy.GatewayMaxBodyBytes

func (h *Handler) HandleChatCompletions(w http.ResponseWriter, r *http.Request) {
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
	var req translate.ChatRequest
	body := decodeRequestBody(w, r, h.maxRequestBodyBytes(), h.maxInflatedBodyBytes())
	defer body.Close()
	rawBody, readErr := body.readForParsing(r.Context(), h.maxInflatedBodyBytes())
	if readErr != nil {
		writeRequestBodyError(w, readErr)
		return
	}
	fields, mediaErr := inspectCompatibilityMedia(rawBody, "chat")
	if mediaErr != nil {
		WriteCapabilityError(w, mediaErr)
		return
	}
	// Exclusive IR ingress: wire unmarshal + DecodeChat ClientParams overlay.
	var err error
	req, err = translate.ParseChat(rawBody)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if id := conversationIDFromRequest(r, fields, len(rawBody)); id != "" {
		r = r.WithContext(WithConversationID(r.Context(), id))
	}
	if len(req.Messages) == 0 {
		writeErr(w, http.StatusBadRequest, "invalid_request", "messages required")
		return
	}
	if err := translate.ValidateChatRequest(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	timing.MarkParsed(time.Now().UTC())
	execution, err := h.PrepareChatExecution(r, req)
	if err != nil {
		writeChatHTTPError(w, err)
		return
	}
	req = execution.Request
	publicModel := execution.PublicModel
	prefer := execution.Prefer
	providerFilter := execution.ProviderFilter
	requestID := execution.RequestID
	started := execution.Started
	ctx := execution.Context
	ctx = executor.WithRawRequest(ctx, translate.ClientProtocolChat, rawBody)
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

		// The heartbeat may commit SSE headers while ChatStreamProxy is still
		// waiting for the upstream head. Account/provider are known as soon as
		// the executor picks a route, so the timer reads them from this hint
		// and includes them in the first flush.
		routeHint := &executor.StreamRouteHint{}
		ctx = executor.WithStreamRouteHint(ctx, routeHint)

		setStreamHeaders := func() {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Connection", "keep-alive")
			w.Header().Set("X-Accel-Buffering", "no")
			accountID, provider := routeHint.Get()
			applyStreamIdentityHeaders(accountID, firstNonEmpty(provider, providerFilter))
		}
		markCommitted := func() { routeHint.MarkHeadersCommitted() }

		// Start heartbeating before blocking on the upstream head. Silence
		// while waiting for that head (or a long prefill) is what turns a
		// healthy turn into an aborted connection; the request body has
		// already been read by this point.
		heartbeat := newStreamHeartbeat(w)
		heartbeat.Arm(setStreamHeaders, markCommitted)

		upstream, err := h.Executor.ChatStreamProxy(ctx, req, prefer, providerFilter)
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
				if status != accounts.RequestStatusCanceled {
					// The connection is already in its error path; a failed
					// write here cannot be acted on. Still close with [DONE]
					// so OpenAI clients do not hang waiting for a terminal
					// frame (same contract as the mid-stream relay path).
					_ = writeStructuredStreamError(w, err)
					closeOpenAIStreamDone(w)
				}
				return
			}
			h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, accounts.RequestStatusError, upstream.TTFBMs, nil, err, upstream.AttemptCount, upstream.ReasoningLevel)
			WriteClassifiedErr(w, err)
			return
		}
		committed := heartbeat.Adopt()
		defer upstream.Response.Body.Close()
		if heartbeat.clientGone() != nil || r.Context().Err() != nil {
			// The client left during the heartbeat wait. Do not record this
			// as a normal stream open; the headers may already be on the
			// wire, but no upstream tokens were relayed. CommitSession stays
			// uncalled: it binds only a stream that finished without a client
			// error, and this one ended because the client left.
			h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, accounts.RequestStatusCanceled, upstream.TTFBMs, nil, context.Canceled, upstream.AttemptCount, upstream.ReasoningLevel)
			return
		}
		h.finishRequestLog(requestID, started, req, publicModel, upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter), upstream.Routing, accounts.RequestStatusStreaming, upstream.TTFBMs, nil, nil, upstream.AttemptCount, upstream.ReasoningLevel)
		if !committed {
			setStreamHeaders()
			applyStreamIdentityHeaders(upstream.AccountID, firstNonEmpty(upstream.Provider, providerFilter))
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			markCommitted()
		}
		stats, relayErr := relayOpenAIClientStream(w, upstream, firstNonEmpty(publicModel, req.Model), execution.ToolNames)
		status := streamLogStatus(relayErr, stats.SawDone, r.Context().Err() != nil)
		h.recordStreamDiagnostic(requestID, upstream, started, stats, relayErr, r.Context().Err())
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
		if relayErr == nil {
			h.Executor.CommitSession(ctx, req, upstream.Routing, firstNonEmpty(upstream.PoolAccountID, upstream.AccountID))
		}
		if relayErr != nil {
			// The upstream answered 200 and failed inside the stream, so the
			// executor's attempt loop never saw it. Feed the classified state
			// back into the pool so the next request can route around a
			// quota-exhausted account. Use req.Model (prefix-stripped by
			// resolveProviderFilter) so the cooldown key matches PickRoute.
			h.observeCompatibilityStreamFailure(r, execution, upstream, relayErr)
			// RelayOpenAIStream already wrote a structured SSE error for an
			// upstream read failure. Close the OpenAI stream with its normal
			// terminal frame instead of aborting the handler: a dropped chunked
			// connection is what clients report as a silent hang.
			if !stats.SawDone && r.Context().Err() == nil && !IsStreamClientDisconnect(relayErr) {
				closeOpenAIStreamDone(w)
			}
			return
		}
		return
	}

	res, err := h.Executor.ChatNonStream(ctx, req, prefer, providerFilter)
	if err != nil {
		h.finishRequestLog(requestID, started, req, publicModel, res.AccountID, firstNonEmpty(res.Provider, providerFilter), res.Routing, accounts.RequestStatusError, 0, nil, err, res.AttemptCount, res.ReasoningLevel)
		WriteClassifiedErr(w, err)
		return
	}
	if publicModel != "" {
		res.Model = publicModel
	}
	res.ToolCalls = translate.RestoreToolCallNames(res.ToolCalls, execution.ToolNames)
	if len(res.NativeChatJSON) > 0 {
		// The upstream already returned a chat.completion. Re-serialize only the
		// portable tool names and the public model alias; every unknown member
		// and nested shape survives.
		body := translate.RestoreToolCallNames(res.NativeChatJSON, execution.ToolNames)
		if rewritten, err := translate.RewriteJSONModel(body, publicModel); err == nil {
			body = rewritten
		}
		nativePrompt, nativeCompletion, nativeCached, finishReason := nativeChatUsage(body)
		h.finishRequestLog(requestID, started, req, publicModel, res.AccountID, firstNonEmpty(res.Provider, providerFilter), res.Routing, accounts.RequestStatusOK, 0, &StreamRelayStats{
			PromptTokens: nativePrompt, CompletionTokens: nativeCompletion, CachedTokens: nativeCached,
			UsageSource: "native", Model: publicModel, FinishReason: finishReason,
		}, nil, res.AttemptCount, res.ReasoningLevel)
		if res.AccountID != "" {
			w.Header().Set("X-Qoder-Account", res.AccountID)
			w.Header().Set("X-CLI2API-Account", res.AccountID)
		}
		if provider := firstNonEmpty(res.Provider, providerFilter); provider != "" {
			w.Header().Set("X-CLI2API-Provider", provider)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}
	h.finishRequestLog(requestID, started, req, publicModel, res.AccountID, firstNonEmpty(res.Provider, providerFilter), res.Routing, accounts.RequestStatusOK, 0, &StreamRelayStats{
		PromptTokens: ptrInt(res.PromptTokens), CompletionTokens: ptrInt(res.CompletionTokens),
		CacheReadTokens: res.CacheReadTokens, CacheWriteTokens: res.CacheWriteTokens,
		CachedTokens: res.CachedTokens, UsageSource: res.UsageSource, Credits: res.Credits,
		ConsumedCredits: res.ConsumedCredits, Model: res.Model, FinishReason: res.FinishReason,
	}, nil, res.AttemptCount, res.ReasoningLevel)
	message := map[string]any{
		"role":    "assistant",
		"content": res.Content,
	}
	if res.Reasoning != "" {
		message["reasoning_content"] = res.Reasoning
	}
	if res.Refusal != "" {
		message["refusal"] = res.Refusal
		if res.Content == "" {
			message["content"] = nil
		}
	}
	if len(res.ToolCalls) > 0 && string(res.ToolCalls) != "null" {
		message["tool_calls"] = json.RawMessage(res.ToolCalls)
		if res.Content == "" {
			message["content"] = nil
		}
	}
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	// tool_calls is derived only when the payload already carries tool calls.
	var finishReason any
	switch {
	case res.FinishReason != "":
		finishReason = res.FinishReason
	case len(res.ToolCalls) > 0 && string(res.ToolCalls) != "null":
		finishReason = "tool_calls"
	default:
		finishReason = nil
	}
	if res.AccountID != "" {
		w.Header().Set("X-Qoder-Account", res.AccountID)
		w.Header().Set("X-CLI2API-Account", res.AccountID)
	}
	if provider := firstNonEmpty(res.Provider, providerFilter); provider != "" {
		w.Header().Set("X-CLI2API-Provider", provider)
	}
	writeJSON(w, http.StatusOK, map[string]any{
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
	})
}

func (h *Handler) finishRequestLog(requestID string, started time.Time, req translate.ChatRequest, publicModel, accountID, provider, routing, status string, ttfb int, stats *StreamRelayStats, err error, attemptCount int, resolvedReasoning string) {
	if accountID != "" && h.AfterAccountUse != nil && status != accounts.RequestStatusStarted && status != accounts.RequestStatusStreaming {
		h.AfterAccountUse(accountID, firstNonEmpty(req.Model, publicModel))
	}
	if h.Recorder == nil || requestID == "" {
		return
	}
	if status == accounts.RequestStatusOK && stats != nil && incompleteFinishReason(stats.FinishReason) != "" {
		status = accounts.RequestStatusIncomplete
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
		entry.PromptTokens = stats.PromptTokens
		entry.CompletionTokens = stats.CompletionTokens
		// Native relays and several OpenAI-compatible providers only populate
		// CachedTokens; the request log's cache column reads CacheReadTokens.
		// Falling back keeps the cache-hit metric honest instead of showing 0.
		cacheRead := stats.CacheReadTokens
		if cacheRead == nil {
			cacheRead = stats.CachedTokens
		}
		entry.CacheReadTokens = cacheRead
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
	if err != nil {
		classified := ClassifyAPIError(err)
		entry.ErrorKind = classified.Kind
		entry.ErrorCode = classified.Code
		entry.ErrorMessage = classified.Message
		if entry.Status == accounts.RequestStatusError && classified.Kind == accounts.KindCanceled {
			entry.Status = accounts.RequestStatusCanceled
		}
	}
	h.Recorder.Finish(entry)
	logCacheDiagnostics(entry, routing)
	if stats != nil && status != accounts.RequestStatusStarted && status != accounts.RequestStatusStreaming {
		detail := accounts.RequestUsageDetail{
			RequestID: requestID,
			CreatedAt: started,
			Provider:  provider,
			Credit:    entry.Credits,
			Unit:      "credits",
			Source:    strings.TrimSpace(stats.UsageSource),
			Estimated: strings.EqualFold(strings.TrimSpace(stats.UsageSource), "estimate"),
		}
		if detail.Source == "" && detail.Credit != nil {
			detail.Source = "upstream"
		}
		if detail.Value == nil && (detail.Source != "" || (entry.PromptTokens != nil || entry.CompletionTokens != nil)) {
			// Providers that report token counts without credits still get a
			// provenance row with unknown value rather than inventing zero
			// credits; Estimated is only true when the upstream marked it so.
			if detail.Source == "" {
				detail.Source = "upstream_tokens"
			}
		}
		h.Recorder.UsageDetail(detail)
	}
}

func (h *Handler) recordStreamDiagnostic(requestID string, upstream executor.StreamResult, started time.Time, stats StreamRelayStats, relayErr, contextErr error) {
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
		FinishReason:  providers.RedactUpstreamBody(stats.FinishReason, 128),
	}
	if response := upstream.Response; response != nil {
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
	var outputLimit string
	if limit := upstream.OutputTokenLimit; limit != nil {
		diagnostic.RequestedMaxOutputTokens = &limit.Requested
		diagnostic.CatalogMaxOutputTokens = &limit.Catalog
		diagnostic.SentMaxOutputTokens = &limit.Sent
		outputLimit = fmt.Sprintf(" requested_max_output_tokens=%d catalog_max_output_tokens=%d sent_max_output_tokens=%d completion_tokens=%v",
			limit.Requested, limit.Catalog, limit.Sent, optionalInt(stats.CompletionTokens))
	}
	h.Recorder.StreamDiagnostic(diagnostic)
	log.Printf("stream diagnostic request_id=%q upstream_status=%v events=%d bytes=%d last_event=%q upstream_done=%t gateway_synthesized_done=%t client_done=%t finish_reason=%q output=%t done_before_finish=%t terminal_write=%q cancel_source=%q relay_error=%q%s",
		requestID, optionalInt(diagnostic.UpstreamStatus), stats.SSEEventCount, stats.BytesRead, stats.LastEvent, stats.SawUpstreamDone, stats.GatewaySynthesizedDone, stats.SawDone,
		diagnostic.FinishReason, stats.SawOutput, stats.DoneBeforeFinish, streamTerminalWriteResult(relayErr), diagnostic.CancellationSource, diagnostic.RelayError, outputLimit)
}

func streamTerminalWriteResult(err error) string {
	if err == nil {
		return "completed"
	}
	var writeErr *StreamRelayWriteError
	if errors.As(err, &writeErr) {
		return "client_write_failed"
	}
	// Relay semantic errors are returned after their structured SSE error was
	// written successfully. They describe an incomplete upstream stream, not a
	// failed write to the client.
	return "error_frame_written"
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

// nativeChatUsage reads the OpenAI usage object from a buffered
// chat.completion. A native response is relayed byte-for-byte, so without this
// the request log would report zero tokens for every non-stream call.
func nativeChatUsage(raw []byte) (prompt, completion, cached *int, finishReason string) {
	var body struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens         *int `json:"prompt_tokens"`
			CompletionTokens     *int `json:"completion_tokens"`
			CacheReadTokens      *int `json:"cache_read_tokens"`
			CacheReadInputTokens *int `json:"cache_read_input_tokens"`
			PromptCacheHitTokens *int `json:"prompt_cache_hit_tokens"`
			CachedTokens         *int `json:"cached_tokens"`
			PromptTokensDetails  *struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			InputTokensDetails *struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, nil, nil, ""
	}
	for _, choice := range body.Choices {
		if incompleteFinishReason(choice.FinishReason) != "" {
			finishReason = choice.FinishReason
			break
		}
	}
	if body.Usage == nil {
		return nil, nil, nil, finishReason
	}
	u := body.Usage
	prompt = u.PromptTokens
	completion = u.CompletionTokens
	cached = firstNonNilInt(u.CacheReadTokens, u.CacheReadInputTokens, u.PromptCacheHitTokens, u.CachedTokens)
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens != nil {
		cached = u.PromptTokensDetails.CachedTokens
	} else if u.InputTokensDetails != nil && u.InputTokensDetails.CachedTokens != nil {
		cached = u.InputTokensDetails.CachedTokens
	}
	return prompt, completion, cached, finishReason
}

func firstNonNilInt(values ...*int) *int {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func affinityDebugOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLI2API_AFFINITY_DEBUG"))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}
