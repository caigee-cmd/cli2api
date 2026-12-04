package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// dispatchAttempt owns the immutable route target and records one upstream
// request. The worker label is only used for presentation, not feedback.
type dispatchAttempt struct {
	target     dispatchTarget
	index      int
	started    time.Time
	httpStatus int
}

func (a dispatchAttempt) record(e ChatExecutor, ctx context.Context, status string, classified Classified, usage accounts.RequestAttempt) {
	finished := time.Now().UTC()
	latency := int(finished.Sub(a.started).Milliseconds())
	usage.AttemptIndex, usage.AccountID = a.index, a.target.item.ID
	usage.StartedAt, usage.FinishedAt, usage.LatencyMs = a.started, &finished, &latency
	usage.Status = status
	if a.httpStatus != 0 {
		usage.HTTPStatus = ptrInt(a.httpStatus)
	}
	usage.ErrorKind, usage.ErrorMessage = classified.Kind, truncateErr(classified.Message)
	if classified.RequestState != "" {
		usage.RequestState = classified.RequestState
		usage.RequestSent = classified.RequestState == RequestStateSent || classified.RequestState == RequestStateMaybeSent
	} else if status == accounts.AttemptStatusOK {
		usage.RequestState, usage.RequestSent = RequestStateSent, true
	}
	if usage.ErrorCode == "" {
		usage.ErrorCode = classified.Code
	}
	if usage.Model == "" {
		usage.Model = classified.Model
	}
	if usage.Phase == "" {
		usage.Phase = classified.Phase
	}
	if usage.CooldownScope == "" {
		usage.CooldownScope = classified.Scope
	}
	if usage.InternalRetries == 0 {
		usage.InternalRetries = classified.InternalRetries
	}
	e.recordAttempt(ctx, usage)
}

// feedback never resolves the model again: a catalog or alias can change
// while the request is on the wire.
func (e ChatExecutor) feedback(ctx context.Context, target dispatchTarget, source string, classified Classified) {
	if e.Pool == nil || target.item.ID == "" {
		return
	}
	switch classified.Kind {
	case "", accounts.KindCanceled, accounts.KindInvalidRequest:
		return
	case accounts.KindModelNotAvailable:
		e.handleModelAvailabilityFailure(RequestIDFromContext(ctx), source, target.item.ID, target.cooldownKey, classified)
		return
	case accounts.KindRateLimit:
		classified.Model = target.cooldownKey
	}
	e.Pool.MarkClassified(target.item.ID, classified)
}

func (e ChatExecutor) dispatchError(ctx context.Context, l *routeLoop, a dispatchAttempt, label, source string, classified Classified, err error) (bool, error) {
	status := accounts.AttemptStatusError
	retry := false
	if canceled := dispatchCancellation(ctx, err, classified); canceled != nil {
		err = canceled
		classified = ClassifyError(canceled)
		l.lastTarget, l.lastLabel, l.lastErr = a.target, label, err
	} else {
		e.feedback(ctx, a.target, source, classified)
		retry = l.failover(e, a.target, label, classified, err) && ctx.Err() == nil
		if retry {
			status = accounts.AttemptStatusFailover
		}
	}
	a.record(e, ctx, status, classified, accounts.RequestAttempt{})
	return retry, err
}

func (e ChatExecutor) ChatNonStream(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) (ChatResult, error) {
	return e.ChatNonStreamPrepared(ctx, req, routeInputFromContext(ctx, req, prefer, providerFilter))
}

func (e ChatExecutor) ChatNonStreamPrepared(ctx context.Context, req translate.ChatRequest, route RouteInput) (result ChatResult, returnErr error) {
	ctx = dispatchContext(ctx, route)
	l := e.newRouteLoop(route, req.Model, nil)
	defer func() { result.Routing = l.routing.Source }()
	for l.index < l.attempts {
		if err := ctx.Err(); err != nil {
			return l.chatError(err)
		}
		target, index, err := l.pickNextReserved(e)
		if err != nil {
			return l.chatError(err)
		}
		result, classified, a, err := e.nonStreamAttempt(ctx, target, index, l.headerAccount(target, index), req)
		if err == nil {
			if validationErr := validateChatToolResult(route.Tooling, result); validationErr != nil {
				classified, err = upstreamToolValidationError(validationErr)
				retry, retryErr := e.dispatchError(ctx, &l, a, result.AccountID, "chat_non_stream", classified, err)
				e.releaseInFlight(l.requestID, target.item.ID)
				if !retry {
					return l.chatError(retryErr)
				}
				continue
			}
			e.Pool.markRouteOK(target.item, target.cooldownKey)
			e.bindSession(l.routing, target.item.ID)
			a.record(e, ctx, accounts.AttemptStatusOK, Classified{}, accounts.RequestAttempt{
				PromptTokens: ptrInt(result.PromptTokens), CompletionTokens: ptrInt(result.CompletionTokens), UsageSource: result.UsageSource,
				InternalRetries: result.InternalRetries,
			})
			e.releaseInFlight(l.requestID, target.item.ID)
			return result, nil
		}
		retry, err := e.dispatchError(ctx, &l, a, result.AccountID, "chat_non_stream", classified, err)
		e.releaseInFlight(l.requestID, target.item.ID)
		if !retry {
			return l.chatError(err)
		}
	}
	return l.chatError(noAccountsError("no accounts available"))
}

func (e ChatExecutor) nonStreamAttempt(ctx context.Context, target dispatchTarget, index int, header string, req translate.ChatRequest) (result ChatResult, classified Classified, attempt dispatchAttempt, returnErr error) {
	item := target.item
	label := item.ID
	attempt = dispatchAttempt{target: target, index: index, started: time.Now().UTC()}
	defer func() {
		result.AccountID, result.PoolAccountID, result.Provider = label, item.ID, target.provider()
		result.AttemptCount, result.CooldownModel = index+1, target.cooldownKey
		result.AggregateFEFO = target.aggregateFEFO
	}()
	if isInProcessItem(item) || e.qoderDirect(item) {
		adapter, ok := e.Providers.Get(target.provider())
		if !ok || adapter.Chat == nil {
			err := fmt.Errorf("provider %s does not implement chat", item.Provider)
			return ChatResult{}, ClassifyError(err), attempt, err
		}
		out, err := adapter.Chat.ChatNonStream(ctx, item.ID, target.request(req))
		if err != nil {
			classified := ClassifyError(err)
			return ChatResult{}, classified, attempt, NewExecutionError(classified, err)
		}
		logResolvedReasoning(ctx, "chat_non_stream", item, target.memberModel, out.ReasoningLevel)
		return ChatResult{
			Model: out.Model, Content: out.Content, Reasoning: out.Reasoning, ToolCalls: out.ToolCalls, FinishReason: out.FinishReason,
			PromptTokens: out.PromptTokens, CompletionTokens: out.CompletionTokens, CacheReadTokens: out.CacheReadTokens, CacheWriteTokens: out.CacheWriteTokens,
			CachedTokens: out.CacheReadTokens, UsageSource: out.UsageSource, ConsumedCredits: out.Credits, ReasoningLevel: out.ReasoningLevel,
			InternalRetries: out.InternalRetries,
		}, Classified{}, attempt, nil
	}
	resp, classified, err := e.openWorker(ctx, target, header, req, false)
	if resp != nil {
		label = firstNonEmpty(resp.Header.Get("X-Qoder-Account"), label)
		attempt.httpStatus = resp.StatusCode
	}
	if err != nil {
		return ChatResult{}, classified, attempt, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponseBytes+1))
	if err == nil && len(body) > maxWorkerResponseBytes {
		err = fmt.Errorf("worker response exceeds %d bytes", maxWorkerResponseBytes)
	}
	if err == nil {
		result, err = decodeChatResult(req, body)
	}
	if err != nil {
		classified = Classify(502, err.Error(), "", accounts.KindUnavailable, "")
		return ChatResult{}, classified, attempt, NewExecutionError(classified, err)
	}
	result.ReasoningLevel = RequestedReasoningLevel(req)
	logResolvedReasoning(ctx, "chat_non_stream", item, target.memberModel, result.ReasoningLevel)
	return result, Classified{}, attempt, nil
}

func (e ChatExecutor) openWorker(ctx context.Context, target dispatchTarget, header string, req translate.ChatRequest, stream bool) (*http.Response, Classified, error) {
	payload, err := json.Marshal(buildWorkerChatPayload(target.request(req), stream))
	if err != nil {
		return nil, Classified{}, err
	}
	httpReq, err := e.newWorkerRequest(ctx, target.item, payload, header)
	if err != nil {
		return nil, Classified{}, err
	}
	client := e.HTTPClient
	if stream {
		client = e.streamHTTPClient()
	} else if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if requestContextDone(ctx, err) {
			return nil, ClassifyError(ctx.Err()), err
		}
		classified := Classify(0, err.Error(), "", accounts.KindUnavailable, "")
		return nil, classified, NewExecutionError(classified, fmt.Errorf("worker %s request failed: %w", target.item.ID, err))
	}
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponseBytes))
		resp.Body.Close()
		classified := classifyWorkerErr(resp, strings.TrimSpace(string(body)))
		return resp, classified, newUpstreamResponseError(classified)
	}
	return resp, Classified{}, nil
}

func (e ChatExecutor) ChatStreamProxy(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) (StreamResult, error) {
	return e.ChatStreamProxyPrepared(ctx, req, nil, routeInputFromContext(ctx, req, prefer, providerFilter))
}

// ChatStreamProxyNativeResponses retries only native-capable adapters.
func (e ChatExecutor) ChatStreamProxyNativeResponses(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string) (StreamResult, error) {
	return e.ChatStreamProxyNativeResponsesPrepared(ctx, req, native, routeInputFromContext(ctx, req, prefer, providerFilter))
}

func (e ChatExecutor) ChatStreamProxyPrepared(ctx context.Context, req translate.ChatRequest, _ *translate.NativeResponsesRequest, route RouteInput) (StreamResult, error) {
	return e.chatStreamProxy(ctx, req, nil, route)
}

func (e ChatExecutor) ChatStreamProxyNativeResponsesPrepared(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, route RouteInput) (StreamResult, error) {
	if native == nil || e.Providers == nil {
		return StreamResult{}, providers.ErrUnsupported
	}
	return e.chatStreamProxy(ctx, req, native, route)
}

// nativeResponsesCompatFallback keeps the named aggregate candidate set intact
// when the original Responses body can be represented by the shared Chat form.
// Non-aggregate requests retain the existing native-only route contract.
func nativeResponsesCompatFallback(plan *AggregatePlan, native *translate.NativeResponsesRequest) bool {
	if plan == nil || native == nil {
		return false
	}
	_, err := native.Compat()
	return err == nil
}

func (e ChatExecutor) chatStreamProxy(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, route RouteInput) (result StreamResult, returnErr error) {
	ctx = dispatchContext(ctx, route)
	optionalNative := nativeResponsesCompatFallback(route.AggregatePlan, native)
	var eligible func(Item) bool
	if native != nil {
		eligible = e.nativeResponsesEligible
		if optionalNative {
			eligible = nil
		}
	}
	l := e.newRouteLoop(route, req.Model, eligible)
	defer func() { result.Routing = l.routing.Source }()
	started := time.Now()
	upstream, a, err := e.openRoutedStream(ctx, &l, req, native, optionalNative)
	if err != nil {
		return upstream, err
	}
	upstream.TTFBMs = int(time.Since(started).Milliseconds())
	// Provisional affinity permits a follow-up while a stream is open.
	// A late upstream failure only invalidates a binding to this account.
	completion := &streamCompletion{attempt: a, sessionKey: l.routing.SessionKey, requestID: l.requestID, internalRetries: upstream.InternalRetries}
	if ctx.Err() == nil {
		completion.bindingVersion = e.bindSession(l.routing, a.target.item.ID)
	}
	upstream.completion = completion
	upstream.Response.Body = &releaseCloser{ReadCloser: upstream.Response.Body, release: func() {
		// Legacy callers that close without relaying did not confirm success.
		e.completeStream(ctx, completion, context.Canceled)
		e.releaseInFlight(l.requestID, a.target.item.ID)
	}}
	return upstream, nil
}

// openRoutedStream retries only failures before an accepted first event.
// It leaves the accepted attempt reserved for the relay or collector.
func (e ChatExecutor) openRoutedStream(ctx context.Context, l *routeLoop, req translate.ChatRequest, native *translate.NativeResponsesRequest, optionalNative bool) (StreamResult, dispatchAttempt, error) {
	for l.index < l.attempts {
		if err := ctx.Err(); err != nil {
			r, err := l.streamError(err)
			return r, dispatchAttempt{}, err
		}
		target, index, err := l.pickNextReserved(e)
		if err != nil {
			r, err := l.streamError(err)
			return r, dispatchAttempt{}, err
		}
		noteStreamRoute(ctx, target.item.ID, target.provider())
		result, classified, a, err := e.streamAttempt(ctx, target, index, l.headerAccount(target, index), req, native, optionalNative)
		if err == nil {
			return result, a, nil
		}
		retry, err := e.dispatchError(ctx, l, a, result.AccountID, "chat_stream_open", classified, err)
		e.releaseInFlight(l.requestID, target.item.ID)
		if !retry {
			return result, a, err
		}
	}
	r, err := l.streamError(noAccountsError("no accounts available"))
	return r, dispatchAttempt{}, err
}

func (e ChatExecutor) streamAttempt(ctx context.Context, target dispatchTarget, index int, header string, req translate.ChatRequest, native *translate.NativeResponsesRequest, optionalNative bool) (StreamResult, Classified, dispatchAttempt, error) {
	item := target.item
	a := dispatchAttempt{target: target, index: index, started: time.Now().UTC()}
	result := StreamResult{AccountID: item.ID, PoolAccountID: item.ID, Provider: target.provider(), AttemptCount: index + 1, CooldownModel: target.cooldownKey, AggregateFEFO: target.aggregateFEFO, RequestState: RequestStateSent}
	var resp *http.Response
	var err error
	var classified Classified
	workerAttempt := false
	inProcess := isInProcessItem(item) || e.qoderDirect(item)
	var resolved providers.ResolvedChat
	adapter, _ := e.Providers.Get(target.provider())
	switch {
	case native != nil && adapter.NativeResponses != nil:
		resp, resolved, err = adapter.NativeResponses.ResponsesStream(ctx, item.ID, native, providers.RequestOptions{
			Model: target.upstreamModel, DropSystemPrompt: item.DropSystemPrompt && target.provider() != "qoder",
		})
		result.NativeResponses = err == nil
	case native != nil && optionalNative && inProcess && adapter.Chat != nil:
		resp, resolved, err = adapter.Chat.ChatStream(ctx, item.ID, target.request(req))
	case native != nil && optionalNative && !inProcess:
		workerAttempt = true
		resp, classified, err = e.openWorker(ctx, target, header, req, true)
	case native == nil && inProcess && adapter.Chat != nil:
		resp, resolved, err = adapter.Chat.ChatStream(ctx, item.ID, target.request(req))
	case native == nil && !inProcess:
		workerAttempt = true
		resp, classified, err = e.openWorker(ctx, target, header, req, true)
	default:
		err = providers.ErrUnsupported
	}
	result.ReasoningLevel = resolved.ReasoningLevel
	result.InternalRetries = resolved.InternalRetries
	if workerAttempt {
		if resp != nil {
			a.httpStatus = resp.StatusCode
			result.AccountID = firstNonEmpty(resp.Header.Get("X-Qoder-Account"), result.AccountID)
			noteStreamRoute(ctx, result.AccountID, target.provider())
		}
		if err != nil {
			return result, classified, a, err
		}
		result.ReasoningLevel = RequestedReasoningLevel(req)
	} else if err != nil {
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		if errors.Is(err, providers.ErrUnsupported) {
			return result, Classified{Kind: accounts.KindInvalidRequest, Message: err.Error()}, a, err
		}
		classified := ClassifyError(err)
		return result, classified, a, NewExecutionError(classified, err)
	}
	if resp == nil || resp.Body == nil {
		err := StreamIncompleteError()
		return result, ClassifyError(err), a, err
	}
	a.httpStatus = resp.StatusCode
	body, classified, err := probeStreamBody(resp.Body)
	if err != nil {
		if classified.Kind == "" {
			classified = ClassifyError(err)
		}
		return result, classified, a, NewExecutionError(classified, err)
	}
	resp.Body = body
	result.Response = resp
	result.TTFBMs = int(time.Since(a.started).Milliseconds())
	logResolvedReasoning(ctx, "chat_stream", item, target.memberModel, result.ReasoningLevel)
	return result, Classified{}, a, nil
}

type streamCompletion struct {
	once            sync.Once
	attempt         dispatchAttempt
	requestID       string
	sessionKey      string
	bindingVersion  uint64
	internalRetries int
}

// FinishStream reports the terminal result of an accepted relay. Call before
// closing the body; client cancellation must not cool the upstream account.
func (e ChatExecutor) FinishStream(ctx context.Context, result StreamResult, err error) {
	if result.completion != nil {
		e.completeStream(ctx, result.completion, err)
	} else if err != nil && dispatchCancellation(ctx, err, ClassifyError(err)) == nil {
		e.ObserveStreamFailure(result.PoolAccountID, err, result.CooldownModel)
	}
}

func (e ChatExecutor) completeStream(ctx context.Context, completion *streamCompletion, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = context.WithValue(ctx, requestIDKey{}, completion.requestID)
	completion.once.Do(func() {
		a := completion.attempt
		if err == nil {
			e.Pool.markRouteOK(a.target.item, a.target.cooldownKey)
			e.SessionAffinity.touchVersion(completion.sessionKey, completion.bindingVersion)
			a.record(e, ctx, accounts.AttemptStatusOK, Classified{}, accounts.RequestAttempt{
				InternalRetries: completion.internalRetries,
			})
			return
		}
		classified := ClassifyError(err)
		if canceled := dispatchCancellation(ctx, err, classified); canceled != nil {
			classified = ClassifyError(canceled)
		}
		if classified.Kind == accounts.KindQuota && classified.Cooldown <= 0 {
			classified.Cooldown = NextLocalMidnightCooldown()
		}
		e.feedback(ctx, a.target, "stream_body", classified)
		if classified.Failover {
			e.SessionAffinity.forgetVersion(completion.sessionKey, completion.bindingVersion)
		}
		a.record(e, ctx, accounts.AttemptStatusError, classified, accounts.RequestAttempt{})
	})
}

// releaseCloser transfers the reservation to the caller, who must close the
// body after consuming or abandoning it.
type releaseCloser struct {
	io.ReadCloser
	once    sync.Once
	release func()
	err     error
}

func (c *releaseCloser) Close() error {
	c.once.Do(func() {
		c.err = c.ReadCloser.Close()
		c.release()
	})
	return c.err
}

func (e ChatExecutor) NativeResponsesNonStream(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, prefer, providerFilter string) (NativeResponseResult, error) {
	return e.NativeResponsesNonStreamPrepared(ctx, req, native, routeInputFromContext(ctx, req, prefer, providerFilter))
}

// NativeResponsesNonStreamPrepared collects upstream SSE before exposing
// anything to the client. Collection failures may retry within this same loop.
func (e ChatExecutor) NativeResponsesNonStreamPrepared(ctx context.Context, req translate.ChatRequest, native *translate.NativeResponsesRequest, route RouteInput) (result NativeResponseResult, returnErr error) {
	if native == nil || e.Providers == nil {
		return result, providers.ErrUnsupported
	}
	ctx = dispatchContext(ctx, route)
	optionalNative := nativeResponsesCompatFallback(route.AggregatePlan, native)
	var eligible func(Item) bool = e.nativeResponsesEligible
	if optionalNative {
		eligible = nil
	}
	l := e.newRouteLoop(route, req.Model, eligible)
	defer func() { result.Routing = l.routing.Source }()
	for l.index < l.attempts {
		var upstream StreamResult
		var a dispatchAttempt
		if optionalNative {
			if err := ctx.Err(); err != nil {
				r, streamErr := l.streamError(err)
				result = nativeResponsesResultFromStream(r)
				return result, streamErr
			}
			target, index, err := l.pickNextReserved(e)
			if err != nil {
				r, streamErr := l.streamError(err)
				result = nativeResponsesResultFromStream(r)
				return result, streamErr
			}
			noteStreamRoute(ctx, target.item.ID, target.provider())
			if !e.nativeResponsesEligible(target.item) {
				chatResult, classified, attempt, attemptErr := e.nonStreamAttempt(ctx, target, index, l.headerAccount(target, index), req)
				result = nativeResponsesResultFromChat(chatResult)
				if attemptErr == nil {
					if validationErr := validateChatToolResult(route.Tooling, chatResult); validationErr != nil {
						classified, attemptErr = upstreamToolValidationError(validationErr)
						retry, retryErr := e.dispatchError(ctx, &l, attempt, chatResult.AccountID, "chat_non_stream", classified, attemptErr)
						e.releaseInFlight(l.requestID, target.item.ID)
						if !retry {
							return result, retryErr
						}
						continue
					}
					e.Pool.markRouteOK(target.item, target.cooldownKey)
					e.bindSession(l.routing, target.item.ID)
					attempt.record(e, ctx, accounts.AttemptStatusOK, Classified{}, accounts.RequestAttempt{
						PromptTokens: ptrInt(chatResult.PromptTokens), CompletionTokens: ptrInt(chatResult.CompletionTokens), UsageSource: chatResult.UsageSource,
					})
					e.releaseInFlight(l.requestID, target.item.ID)
					return result, nil
				}
				retry, attemptErr := e.dispatchError(ctx, &l, attempt, chatResult.AccountID, "chat_non_stream", classified, attemptErr)
				e.releaseInFlight(l.requestID, target.item.ID)
				if !retry {
					return result, attemptErr
				}
				continue
			}
			var classified Classified
			upstream, classified, a, err = e.streamAttempt(ctx, target, index, l.headerAccount(target, index), req, native, true)
			if err != nil {
				retry, err := e.dispatchError(ctx, &l, a, upstream.AccountID, "chat_stream_open", classified, err)
				e.releaseInFlight(l.requestID, target.item.ID)
				result = nativeResponsesResultFromStream(upstream)
				if !retry {
					return result, err
				}
				continue
			}
		} else {
			var err error
			upstream, a, err = e.openRoutedStream(ctx, &l, req, native, false)
			result = nativeResponsesResultFromStream(upstream)
			if err != nil {
				return result, err
			}
		}
		result = nativeResponsesResultFromStream(upstream)
		collected, err := translate.CollectResponses(upstream.Response.Body)
		upstream.Response.Body.Close()
		if err == nil {
			result.Response, result.FinishReason = collected.Response, collected.FinishReason
			result.PromptTokens, result.OutputTokens, result.CachedTokens = collected.InputTokens, collected.OutputTokens, collected.CachedTokens
			if validationErr := validateNativeToolResult(route.Tooling, result); validationErr != nil {
				classified, attemptErr := upstreamToolValidationError(validationErr)
				retry, retryErr := e.dispatchError(ctx, &l, a, upstream.AccountID, "native_responses_body", classified, attemptErr)
				e.releaseInFlight(l.requestID, a.target.item.ID)
				if !retry {
					return result, retryErr
				}
				continue
			}
			e.Pool.markRouteOK(a.target.item, a.target.cooldownKey)
			e.bindSession(l.routing, a.target.item.ID)
			a.record(e, ctx, accounts.AttemptStatusOK, Classified{}, accounts.RequestAttempt{PromptTokens: result.PromptTokens, CompletionTokens: result.OutputTokens})
			e.releaseInFlight(l.requestID, a.target.item.ID)
			return result, nil
		}
		err = classifyResponsesCollectionError(err)
		retry, err := e.dispatchError(ctx, &l, a, upstream.AccountID, "native_responses_body", ClassifyError(err), err)
		e.releaseInFlight(l.requestID, a.target.item.ID)
		if !retry {
			return result, err
		}
	}
	return result, l.lastErr
}

func nativeResponsesResultFromStream(upstream StreamResult) NativeResponseResult {
	return NativeResponseResult{
		AccountID: upstream.AccountID, PoolAccountID: upstream.PoolAccountID, Provider: upstream.Provider,
		AttemptCount: upstream.AttemptCount, ReasoningLevel: upstream.ReasoningLevel, CooldownModel: upstream.CooldownModel,
		AggregateFEFO: upstream.AggregateFEFO,
	}
}

func nativeResponsesResultFromChat(chat ChatResult) NativeResponseResult {
	cached := chat.CacheReadTokens
	if cached == nil {
		cached = chat.CachedTokens
	}
	return NativeResponseResult{
		CompatResult: &chat, AccountID: chat.AccountID, PoolAccountID: chat.PoolAccountID, Provider: chat.Provider,
		AttemptCount: chat.AttemptCount, ReasoningLevel: chat.ReasoningLevel, FinishReason: chat.FinishReason,
		PromptTokens: ptrInt(chat.PromptTokens), OutputTokens: ptrInt(chat.CompletionTokens), CachedTokens: cached,
		CooldownModel: chat.CooldownModel, AggregateFEFO: chat.AggregateFEFO,
	}
}

func classifyResponsesCollectionError(err error) error {
	var upstream *translate.ResponsesStreamFailure
	if errors.As(err, &upstream) {
		return ClassifyUpstreamBody(0, upstream.Body)
	}
	if errors.Is(err, translate.ErrResponsesIncomplete) {
		return StreamIncompleteError()
	}
	return StreamReadError(err)
}
