package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// nativeGateAllows reports whether the native slots that implement
// providers.AccountNativeGate allow this account to serve entry. Adapters whose
// native slots exist provider-wide but are protocol-pinned per account (custom)
// answer here, so route hints do not send an account whose credential speaks
// another wire into a native-only path.
func nativeGateAllows(ctx context.Context, accountID string, entry providers.NativeEntry, model string, slots ...any) bool {
	for _, slot := range slots {
		if slot == nil {
			continue
		}
		gate, ok := slot.(providers.AccountNativeGate)
		if !ok {
			continue
		}
		if !gate.SupportsNativeEntry(ctx, accountID, entry, model) {
			return false
		}
	}
	return true
}

func (e ChatExecutor) nativeAnthropicCapable(ctx context.Context, item Item, model string, stream bool) bool {
	if !isInProcessItem(item) || e.Providers == nil {
		return false
	}
	adapter, ok := e.Providers.Get(itemProvider(item))
	if !ok {
		return false
	}
	if stream {
		return adapter.NativeAnthropic != nil &&
			nativeGateAllows(ctx, item.ID, providers.NativeEntryMessages, model, adapter.NativeAnthropic)
	}
	// Non-stream dispatch prefers NativeAnthropicNonStream and only falls back
	// to the stream interface, so gate the slot that will actually be called.
	if adapter.NativeAnthropicNonStream != nil {
		return nativeGateAllows(ctx, item.ID, providers.NativeEntryMessages, model, adapter.NativeAnthropicNonStream)
	}
	if adapter.NativeAnthropic == nil {
		return false
	}
	return nativeGateAllows(ctx, item.ID, providers.NativeEntryMessages, model, adapter.NativeAnthropic)
}

func (e ChatExecutor) nativeAnthropicRouteLoop(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string, stream bool) routeLoop {
	loop := e.newRouteLoop(ctx, prefer, providerFilter, req)
	loop.eligible = func(item Item) bool { return e.nativeAnthropicCapable(ctx, item, loop.attemptModel(item, req), stream) }
	if loop.plan != nil {
		e.applyAggregateAttemptBudget(&loop, req.Model)
	} else {
		loop.attempts = e.attemptsFor(loop.providerFilter, loop.regionFilter, req.Model, loop.allowed, loop.eligible, loop.resolver)
	}
	return loop
}

// HasNativeAnthropicRoute reports whether a ready Anthropic-native account can
// serve a direct Responses → Anthropic bridge. It is only a route hint for the
// gateway; the bridge itself restricts candidates to native Anthropic adapters.
func (e ChatExecutor) HasNativeAnthropicRoute(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) bool {
	if e.Providers == nil || e.Pool == nil {
		return false
	}
	loop := e.newRouteLoop(ctx, prefer, providerFilter, req)
	loop.eligible = func(item Item) bool {
		return e.nativeAnthropicCapable(ctx, item, loop.attemptModel(item, req), req.Stream)
	}
	query := e.routeQuery(loop.prefer, loop.providerFilter, loop.regionFilter, req.Model, loop.allowed, nil, loop.eligible, loop.plan)
	if loop.plan != nil && loop.plan.lockSeatGroup > 0 {
		query = applyFirstSeatLock(query, loop.plan)
	}
	return e.Pool.LenRoute(query) > 0
}

// ResponsesRouteHints checks the same ready set and priority tier for all
// transports. A lower-priority Messages seat must not commandeer a request
// merely because it implements the bridge. A chat fallback requires a real
// implementation; an unconvertible Messages-only account isn't one.
type ResponsesRouteHints struct {
	Bridge, Native, Chat          bool
	AnyNative, AnyBridge, AnyChat bool
}

func (e ChatExecutor) ResponsesRouteHints(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) ResponsesRouteHints {
	var hints ResponsesRouteHints
	if e.Providers == nil || e.Pool == nil {
		return hints
	}
	loop := e.newRouteLoop(ctx, prefer, providerFilter, req)
	q := e.routeQuery(loop.prefer, loop.providerFilter, loop.regionFilter, req.Model, loop.allowed, nil, nil, loop.plan)
	if loop.plan != nil && loop.plan.lockSeatGroup > 0 {
		q = applyFirstSeatLock(q, loop.plan)
	}
	top := int(^uint(0) >> 1)
	pinned := false
	for _, item := range e.Pool.ReadyItems(q) {
		model := loop.attemptModel(item, req)
		native := e.nativeResponsesCapable(ctx, item, model)
		bridge := e.nativeAnthropicCapable(ctx, item, model, req.Stream)
		a, _ := e.Providers.Get(itemProvider(item))
		chat := a.Chat != nil || !isInProcessItem(item)
		hints.AnyChat = hints.AnyChat || chat
		hints.AnyNative = hints.AnyNative || native
		hints.AnyBridge = hints.AnyBridge || bridge
		priority := 0
		if q.PriorityResolver != nil {
			priority = q.PriorityResolver(item)
		}
		pin := item.ID == loop.prefer && loop.prefer != ""
		if priority > top || (priority == top && pinned && !pin) {
			continue
		}
		if priority < top || pin {
			top, pinned = priority, pin
			hints.Native, hints.Bridge, hints.Chat = false, false, false
		}
		hints.Native = hints.Native || native
		hints.Bridge = hints.Bridge || bridge
		hints.Chat = hints.Chat || (!native && !bridge && chat)
	}
	return hints
}

func callNativeAnthropicNonStream(ctx context.Context, adapter providers.Adapter, item Item, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (body json.RawMessage, resolved providers.ResolvedChat, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("provider %s native anthropic panicked: %v", item.Provider, recovered)
		}
	}()
	if adapter.NativeAnthropicNonStream != nil {
		return adapter.NativeAnthropicNonStream.MessagesNonStreamRaw(ctx, item.ID, raw, req, options)
	}
	if adapter.NativeAnthropic == nil {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	resp, resolved, err := adapter.NativeAnthropic.MessagesStreamRaw(ctx, item.ID, raw, req, options)
	if err != nil {
		return nil, resolved, err
	}
	if resp == nil || resp.Body == nil {
		return nil, resolved, fmt.Errorf("provider %s returned no Anthropic stream body", item.Provider)
	}
	defer resp.Body.Close()
	body, err = translate.CollectAnthropicMessages(resp.Body)
	return body, resolved, err
}

func callNativeAnthropicStream(ctx context.Context, adapter providers.Adapter, item Item, raw json.RawMessage, req translate.ChatRequest, options providers.RequestOptions) (resp *http.Response, resolved providers.ResolvedChat, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			resp = nil
			err = fmt.Errorf("provider %s native anthropic stream panicked: %v", item.Provider, recovered)
		}
	}()
	if adapter.NativeAnthropic == nil {
		return nil, providers.ResolvedChat{}, providers.ErrUnsupported
	}
	return adapter.NativeAnthropic.MessagesStreamRaw(ctx, item.ID, raw, req, options)
}

func responsesResponseUsage(raw json.RawMessage) (input, output, cached *int) {
	var parsed struct {
		Usage *struct {
			InputTokens        *int `json:"input_tokens"`
			OutputTokens       *int `json:"output_tokens"`
			InputTokensDetails *struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(raw, &parsed) != nil || parsed.Usage == nil {
		return nil, nil, nil
	}
	input, output = parsed.Usage.InputTokens, parsed.Usage.OutputTokens
	if parsed.Usage.InputTokensDetails != nil {
		cached = parsed.Usage.InputTokensDetails.CachedTokens
	}
	return input, output, cached
}

// NativeAnthropicResponsesNonStream executes a Responses request against an
// Anthropic-native adapter via the direct Responses→Anthropic request and
// Anthropic→Responses response converters. It never falls back to ChatRequest.
func (e ChatExecutor) NativeAnthropicResponsesNonStream(ctx context.Context, req translate.ChatRequest, rawResponses json.RawMessage, prefer, providerFilter string) (result NativeResponseResult, returnErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(rawResponses) == 0 {
		return result, &translate.ProtocolCapabilityError{Field: "body", Capability: "anthropic_messages", Message: "Responses request body required"}
	}
	// The bridge is a non-stream path, so it carries the same route wall-clock
	// budget as ChatNonStream: attempts are canceled when the budget runs out
	// and an expired budget is classified as a route deadline, never as an
	// account failure that would cool a merely slow account.
	requestCtx := ctx
	routeDeadline := time.Now().Add(e.routeWallClockBudget())
	routeCtx, cancelRoute := context.WithDeadline(ctx, routeDeadline)
	defer cancelRoute()
	loop := e.nativeAnthropicRouteLoop(routeCtx, req, prefer, providerFilter, false)
	loop.deadline = routeDeadline
	defer func() { result.Routing = loop.routing.Source }()
	for loop.index < loop.attempts {
		item, err := loop.selectNext(e, req.Model)
		if err != nil {
			attempts, accountID, provider, pickErr := loop.pickFailure(err)
			return NativeResponseResult{AttemptCount: attempts, AccountID: accountID, Provider: provider}, pickErr
		}
		poolID := item.ID
		release, admitted, admissionErr := e.acquireAttemptSlot(loop.ctx, loop.requestID, poolID, item.Provider)
		if admissionErr != nil {
			loop.lastErr = NewExecutionError(ClassifyError(admissionErr), admissionErr)
			loop.excludeProvider(e, item.Provider)
			continue
		}
		if !admitted {
			continue
		}
		i := loop.beginAttempt(e, item, req.Model)
		model := capabilityModel(item, loop.attemptModel(item, req))
		anthropicRaw, convErr := translate.ResponsesToAnthropicMessagesRequest(rawResponses, model)
		if convErr != nil {
			release()
			e.recordCapabilityFailure(ctx, item, i, model, time.Now(), convErr, Classified{Kind: accounts.KindInvalidRequest, Code: "protocol_conversion_failed", Failover: false}, false)
			return NativeResponseResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, convErr
		}
		adapter, ok := e.Providers.Get(itemProvider(item))
		if !ok {
			release()
			continue
		}
		attemptCtx := routeCtx
		var cancel context.CancelFunc
		if e.NonStreamTimeout > 0 {
			attemptCtx, cancel = context.WithTimeout(routeCtx, e.NonStreamTimeout)
		}
		anthropicReq := req
		anthropicReq.Protocol = translate.ClientProtocolAnthropic
		anthropicReq.Model = model
		started := time.Now()
		anthropicBody, resolved, callErr := callNativeAnthropicNonStream(attemptCtx, adapter, item, anthropicRaw, anthropicReq, providers.RequestOptions{Model: model})
		// Observe the timeout before cleanup: cancel() sets Err even when
		// an adapter returned its own cancellation, not a timer expiry.
		timedOut := errors.Is(attemptCtx.Err(), context.DeadlineExceeded)
		if cancel != nil {
			cancel()
		}
		if requestCtx.Err() != nil {
			// Some adapters return a late success after the caller disconnects.
			// Do not bind the session, mark the account or start a retry.
			callErr = requestCtx.Err()
		} else if errors.Is(routeCtx.Err(), context.DeadlineExceeded) {
			// The whole route ran out of wall-clock budget. Record the attempt
			// and stop without cooling the account: slowness is not a failure
			// signal, and no further candidate may start after the deadline.
			classified := routeDeadlineClassified()
			release()
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: ptrTime(time.Now().UTC()),
				RouteModel: model, Status: accounts.AttemptStatusError,
				ErrorKind: classified.Kind, ErrorCode: classified.Code, ErrorMessage: classified.Message,
			})
			return NativeResponseResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, routeCtx.Err())
		}
		if callErr != nil && ctx.Err() == nil && timedOut && (errors.Is(callErr, context.DeadlineExceeded) || errors.Is(callErr, context.Canceled)) {
			callErr = fmt.Errorf("%w: upstream did not finish within %s", providers.ErrNonStreamTimeout, e.NonStreamTimeout)
		}
		if callErr == nil {
			responsesBody, convertErr := translate.AnthropicMessageToResponsesResponse(anthropicBody, model, loop.requestID)
			if convertErr != nil {
				release()
				e.recordCapabilityFailure(ctx, item, i, model, started, convertErr, Classified{Kind: accounts.KindInvalidRequest, Code: "protocol_conversion_failed", Failover: false}, false)
				return NativeResponseResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, convertErr
			}
			finished := time.Now().UTC()
			latency := int(finished.Sub(started).Milliseconds())
			release()
			e.markOKLatency(poolID, model, latency)
			prompt, output, cached := responsesResponseUsage(responsesBody)
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished,
				RouteModel: model, Status: accounts.AttemptStatusOK, LatencyMs: &latency,
				PromptTokens: prompt, CompletionTokens: output, UsageSource: "upstream",
			})
			e.observeRouting(&loop.routing, poolID)
			e.bindSession(loop.routing, poolID)
			return NativeResponseResult{
				Response: responsesBody, AccountID: item.ID, Provider: loop.resultProvider(item),
				AttemptCount: i + 1, Routing: loop.routing.Source, ReasoningLevel: resolved.ReasoningLevel,
				PromptTokens: prompt, OutputTokens: output, CachedTokens: cached,
			}, nil
		}
		release()
		if requestContextDone(ctx, callErr) {
			classified := ClassifyError(callErr)
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			return NativeResponseResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
		}
		if errors.Is(callErr, providers.ErrUnsupported) {
			classified := ClassifyError(callErr)
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			if loop.index < loop.attempts {
				loop.failover(e, item)
				continue
			}
			return NativeResponseResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
		}
		classified := e.classifyInProcessError(callErr)
		if classified.Kind == accounts.KindModelNotAvailable {
			e.handleModelAvailabilityFailure(loop.requestID, "native_anthropic_bridge", item.ID, model, classified)
		}
		e.markClassified(item.ID, classified, model)
		if loop.canFailover(classified) {
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, true)
			loop.failover(e, item)
			continue
		}
		e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
		return NativeResponseResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, callErr)
	}
	if loop.lastErr != nil {
		return NativeResponseResult{AttemptCount: loop.index, AccountID: lastAccountID(loop.excluded), Provider: loop.providerFilter}, loop.lastErr
	}
	return NativeResponseResult{AttemptCount: loop.index}, NewExecutionError(Classified{Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable, Code: "no_capable_account", Message: "no account supports native Anthropic Messages"}, nil)
}

// NativeAnthropicResponsesStream executes a streaming Responses request against
// an Anthropic-native adapter. The provider's Anthropic SSE is converted to
// Responses SSE directly in a pipe, so the gateway's native Responses relay
// remains a passthrough and never sees an OpenAI Chat delta.
func (e ChatExecutor) NativeAnthropicResponsesStream(ctx context.Context, req translate.ChatRequest, rawResponses json.RawMessage, prefer, providerFilter string) (result StreamResult, returnErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(rawResponses) == 0 {
		return result, &translate.ProtocolCapabilityError{Field: "body", Capability: "anthropic_messages", Message: "Responses request body required"}
	}
	loop := e.nativeAnthropicRouteLoop(ctx, req, prefer, providerFilter, true)
	defer func() { result.Routing = loop.routing.Source }()
	for loop.index < loop.attempts {
		if loop.wallClockExpired() {
			// The route budget is gone before this attempt started. A streaming
			// bridge keeps the caller's context for the body, so the budget is
			// enforced before a retry rather than by canceling a context the
			// relay still reads from.
			classified := routeDeadlineClassified()
			return StreamResult{AttemptCount: loop.index}, NewExecutionError(classified, context.DeadlineExceeded)
		}
		item, err := loop.selectNext(e, req.Model)
		if err != nil {
			attempts, accountID, provider, pickErr := loop.pickFailure(err)
			return StreamResult{AttemptCount: attempts, AccountID: accountID, Provider: provider}, pickErr
		}
		poolID := item.ID
		release, admitted, admissionErr := e.acquireAttemptSlot(loop.ctx, loop.requestID, poolID, item.Provider)
		if admissionErr != nil {
			loop.lastErr = NewExecutionError(ClassifyError(admissionErr), admissionErr)
			loop.excludeProvider(e, item.Provider)
			continue
		}
		if !admitted {
			continue
		}
		i := loop.beginAttempt(e, item, req.Model)
		model := capabilityModel(item, loop.attemptModel(item, req))
		anthropicRaw, convErr := translate.ResponsesToAnthropicMessagesRequest(rawResponses, model)
		if convErr != nil {
			release()
			e.recordCapabilityFailure(ctx, item, i, model, time.Now(), convErr, Classified{Kind: accounts.KindInvalidRequest, Code: "protocol_conversion_failed", Failover: false}, false)
			return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, convErr
		}
		adapter, ok := e.Providers.Get(itemProvider(item))
		if !ok {
			release()
			continue
		}
		anthropicReq := req
		anthropicReq.Protocol = translate.ClientProtocolAnthropic
		anthropicReq.Model = model
		// The attempt keeps the caller's context so the relayed body stays
		// readable after this function returns; the route budget is enforced by
		// the pre-attempt guard above and by the failover gate, not by a
		// deadline that would cancel a committed stream.
		headGuard, headCtx := providers.NewHeadDeadline(ctx, e.StreamFirstByte)
		started := time.Now()
		resp, resolved, callErr := callNativeAnthropicStream(headCtx, adapter, item, anthropicRaw, anthropicReq, providers.RequestOptions{Model: model})
		resp, callErr = headGuard.Complete(resp, callErr)
		if callErr == nil {
			if resp == nil || resp.Body == nil {
				callErr = fmt.Errorf("provider %s returned no Anthropic stream body", item.Provider)
			} else {
				resp.Body = providers.NewIdleBody(resp.Body, e.StreamIdle)
			}
		}
		if callErr != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			release()
			if requestContextDone(ctx, callErr) {
				classified := ClassifyError(callErr)
				e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
			}
			if errors.Is(callErr, providers.ErrUnsupported) {
				classified := ClassifyError(callErr)
				e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
				if loop.index < loop.attempts {
					loop.failover(e, item)
					continue
				}
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
			}
			classified := e.classifyInProcessError(callErr)
			if classified.Kind == accounts.KindModelNotAvailable {
				e.handleModelAvailabilityFailure(loop.requestID, "native_anthropic_stream", item.ID, model, classified)
			}
			e.markClassified(item.ID, classified, model)
			if loop.canFailover(classified) {
				e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, true)
				loop.failover(e, item)
				continue
			}
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, callErr)
		}
		probed, probeClassified, probeErr := probeStreamBody(ctx, resp.Body, remainingFirstByte(started, e.StreamFirstByte))
		if probeErr != nil {
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			release()
			if requestContextDone(ctx, probeErr) {
				classified := ClassifyError(probeErr)
				e.recordCapabilityFailure(ctx, item, i, model, started, probeErr, classified, false)
				return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, probeErr
			}
			classified := probeClassified
			if classified.Kind == "" {
				classified = Classify(0, probeErr.Error(), "", accounts.KindUnavailable, "")
			}
			if classified.Kind == accounts.KindModelNotAvailable {
				e.handleModelAvailabilityFailure(loop.requestID, "native_anthropic_stream_probe", item.ID, model, classified)
			}
			e.markClassified(item.ID, classified, model)
			if loop.canFailover(classified) {
				e.recordCapabilityFailure(ctx, item, i, model, started, probeErr, classified, true)
				loop.failover(e, item)
				continue
			}
			e.recordCapabilityFailure(ctx, item, i, model, started, probeErr, classified, false)
			return StreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, probeErr)
		}
		resp.Body = probed
		ttfb := int(time.Since(started).Milliseconds())
		e.markOKLatency(poolID, model, ttfb)
		headerAt := time.Now().UTC()
		e.recordAttempt(ctx, accounts.RequestAttempt{
			AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &headerAt,
			RouteModel: model, Status: accounts.AttemptStatusOK, HTTPStatus: ptrInt(http.StatusOK), LatencyMs: &ttfb,
			UsageSource: "upstream",
		})
		e.observeRouting(&loop.routing, poolID)
		e.bindSession(loop.routing, poolID)
		pr, pw := io.Pipe()
		originalBody := resp.Body
		go func() {
			convertErr := translate.AnthropicSSEToResponsesSSE(pw, originalBody, model, loop.requestID)
			_ = originalBody.Close()
			_ = pw.CloseWithError(convertErr)
		}()
		header := resp.Header.Clone()
		header.Set("Content-Type", "text/event-stream; charset=utf-8")
		header.Set("Cache-Control", "no-cache")
		header.Set("Connection", "keep-alive")
		converted := &http.Response{
			StatusCode:    http.StatusOK,
			Status:        "200 OK",
			Header:        header,
			Body:          &releaseCloser{ReadCloser: pr, release: release},
			ContentLength: -1,
		}
		return StreamResult{
			Response: converted, AccountID: item.ID, PoolAccountID: item.ID, Provider: loop.resultProvider(item),
			AttemptedModel: model, UsageSource: "upstream", AttemptCount: i + 1, TTFBMs: ttfb,
			Routing: loop.routing.Source, ReasoningLevel: resolved.ReasoningLevel, NativeResponses: true,
		}, nil
	}
	if loop.lastErr != nil {
		return StreamResult{AttemptCount: loop.index, AccountID: lastAccountID(loop.excluded), Provider: loop.providerFilter}, loop.lastErr
	}
	return StreamResult{AttemptCount: loop.index}, NewExecutionError(Classified{Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable, Code: "no_capable_account", Message: "no account supports native Anthropic Messages"}, nil)
}
