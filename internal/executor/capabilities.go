package executor

import (
	"context"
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

// EmbeddingsResult is the executor-level result of one /v1/embeddings call.
type EmbeddingsResult struct {
	Response     providers.EmbeddingsResponse
	AccountID    string
	Provider     string
	Model        string
	Routing      string
	AttemptCount int
}

// GeminiResult is the executor-level result of one non-stream Gemini call.
type GeminiResult struct {
	Response     providers.GeminiResponse
	AccountID    string
	Provider     string
	Model        string
	Routing      string
	AttemptCount int
}

// GeminiStreamResult is the executor-level result of one Gemini stream. The
// caller owns Stream and must Close it; the wrapper releases the pool slot.
type GeminiStreamResult struct {
	Stream       providers.GeminiStream
	AccountID    string
	Provider     string
	Model        string
	Routing      string
	AttemptCount int
	TTFBMs       int
}

func (e ChatExecutor) providerCapabilityAvailable(capability string) bool {
	if e.Providers == nil {
		return false
	}
	for _, id := range e.Providers.IDs() {
		adapter, ok := e.Providers.Get(id)
		if !ok {
			continue
		}
		if adapter.Supports(capability) {
			return true
		}
	}
	return false
}

func (e ChatExecutor) capabilityEligible(capability string) func(Item) bool {
	return func(item Item) bool {
		if !isInProcessItem(item) || e.Providers == nil {
			return false
		}
		adapter, ok := e.Providers.Get(itemProvider(item))
		return ok && adapter.Supports(capability)
	}
}

func (e ChatExecutor) capabilityRouteLoop(ctx context.Context, prefer, providerFilter, model string, stream bool, capability string) routeLoop {
	routeReq := translate.ChatRequest{Model: model, Stream: stream}
	ctx = WithCapability(ctx, capability)
	loop := e.newRouteLoop(ctx, prefer, providerFilter, routeReq)
	loop.eligible = e.capabilityEligible(capability)
	loop.attemptPlan.Capability = capability
	loop.attemptPlan.Protocol = "capability:" + capability
	if loop.plan != nil {
		e.applyAggregateAttemptBudget(&loop, model)
	} else {
		loop.attempts = e.attemptsFor(loop.providerFilter, loop.regionFilter, model, loop.allowed, loop.eligible, loop.resolver)
	}
	return loop
}

func capabilityModel(item Item, routed string) string {
	model := strings.TrimSpace(routed)
	if native := NativeModelID(item, AccountModelID(item, model)); strings.TrimSpace(native) != "" {
		return native
	}
	return model
}

func (e ChatExecutor) recordCapabilityFailure(ctx context.Context, item Item, attemptIndex int, model string, started time.Time, err error, classified Classified, failover bool) {
	finished := time.Now().UTC()
	latency := int(finished.Sub(started).Milliseconds())
	status := accounts.AttemptStatusError
	if failover {
		status = accounts.AttemptStatusFailover
	}
	e.recordAttempt(ctx, accounts.RequestAttempt{
		AttemptIndex: attemptIndex, AccountID: item.ID, StartedAt: started, FinishedAt: &finished,
		RouteModel: model, Status: status, ErrorKind: classified.Kind, ErrorCode: classified.Code,
		ErrorMessage: truncateErr(err.Error()), LatencyMs: &latency,
	})
}

func callEmbeddingsProvider(ctx context.Context, adapter providers.Adapter, item Item, req providers.EmbeddingsRequest) (response providers.EmbeddingsResponse, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("provider %s embeddings panicked: %v", item.Provider, recovered)
		}
	}()
	if adapter.Embeddings == nil {
		return providers.EmbeddingsResponse{}, providers.ErrUnsupported
	}
	return adapter.Embeddings.Embed(ctx, item.ID, req, providers.RequestOptions{Model: req.Model})
}

func callGeminiProvider(ctx context.Context, adapter providers.Adapter, item Item, req providers.GeminiRequest) (response providers.GeminiResponse, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("provider %s gemini panicked: %v", item.Provider, recovered)
		}
	}()
	if adapter.Gemini == nil {
		return providers.GeminiResponse{}, providers.ErrUnsupported
	}
	return adapter.Gemini.GenerateContent(ctx, item.ID, req, providers.RequestOptions{Model: req.Model})
}

func callGeminiStreamProvider(ctx context.Context, adapter providers.Adapter, item Item, req providers.GeminiRequest) (stream providers.GeminiStream, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("provider %s gemini stream panicked: %v", item.Provider, recovered)
		}
	}()
	if adapter.Gemini == nil {
		return nil, providers.ErrUnsupported
	}
	return adapter.Gemini.StreamGenerateContent(ctx, item.ID, req, providers.RequestOptions{Model: req.Model})
}

// Embeddings routes an OpenAI embeddings request to an adapter that explicitly
// implements providers.EmbeddingsProvider. A missing capability is a typed
// unsupported_capability error, never a silent fallback to chat.
func (e ChatExecutor) Embeddings(ctx context.Context, req providers.EmbeddingsRequest, prefer, providerFilter string) (result EmbeddingsResult, returnErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !e.providerCapabilityAvailable(providers.CapabilityEmbeddings) {
		return result, providers.CapabilityMatrix{}.Check(providers.CapabilityEmbeddings)
	}
	loop := e.capabilityRouteLoop(ctx, prefer, providerFilter, req.Model, false, providers.CapabilityEmbeddings)
	defer func() { result.Routing = loop.routing.Source }()
	for loop.index < loop.attempts {
		item, err := loop.selectNext(e, req.Model)
		if err != nil {
			attempts, accountID, provider, pickErr := loop.pickFailure(err)
			return EmbeddingsResult{AttemptCount: attempts, AccountID: accountID, Provider: provider}, pickErr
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
		model := capabilityModel(item, loop.attemptModel(item, translate.ChatRequest{Model: req.Model}))
		adapter, ok := e.Providers.Get(itemProvider(item))
		if !ok || adapter.Embeddings == nil {
			release()
			continue
		}
		attemptReq := req
		attemptReq.Model = model
		started := time.Now()
		response, callErr := callEmbeddingsProvider(ctx, adapter, item, attemptReq)
		finished := time.Now().UTC()
		latency := int(finished.Sub(started).Milliseconds())
		release()
		if callErr == nil {
			e.markOKLatency(poolID, model, latency)
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished,
				RouteModel: model, Status: accounts.AttemptStatusOK, LatencyMs: &latency,
				PromptTokens: ptrInt(response.Usage.PromptTokens), UsageSource: "upstream",
			})
			e.observeRouting(&loop.routing, poolID)
			e.bindSession(loop.routing, poolID)
			return EmbeddingsResult{
				Response: response, AccountID: item.ID, Provider: loop.resultProvider(item), Model: model,
				AttemptCount: i + 1, Routing: loop.routing.Source,
			}, nil
		}
		if requestContextDone(ctx, callErr) {
			classified := ClassifyError(callErr)
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			return EmbeddingsResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
		}
		if errors.Is(callErr, providers.ErrUnsupported) {
			classified := ClassifyError(callErr)
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			return EmbeddingsResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
		}
		classified := e.classifyInProcessError(callErr)
		if classified.Kind == accounts.KindModelNotAvailable {
			e.handleModelAvailabilityFailure(loop.requestID, "embeddings", item.ID, model, classified)
		}
		e.markClassified(item.ID, classified, model)
		if loop.canFailover(classified) {
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, true)
			loop.failover(e, item)
			continue
		}
		e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
		return EmbeddingsResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, callErr)
	}
	if loop.lastErr != nil {
		return EmbeddingsResult{AttemptCount: loop.index, AccountID: lastAccountID(loop.excluded), Provider: loop.providerFilter}, loop.lastErr
	}
	return EmbeddingsResult{AttemptCount: loop.index}, NewExecutionError(Classified{Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable, Code: "no_capable_account", Message: "no account supports embeddings"}, nil)
}

type prefetchedGeminiStream struct {
	first *providers.GeminiResponse
	inner providers.GeminiStream
}

func (s *prefetchedGeminiStream) Next(ctx context.Context) (providers.GeminiResponse, error) {
	if s == nil || s.inner == nil {
		return providers.GeminiResponse{}, io.EOF
	}
	if s.first != nil {
		response := *s.first
		s.first = nil
		return response, nil
	}
	return s.inner.Next(ctx)
}

func (s *prefetchedGeminiStream) Close() error {
	if s == nil || s.inner == nil {
		return nil
	}
	return s.inner.Close()
}

// idleGeminiStream wraps a provider GeminiStream with the same idle timeout
// semantics that providers.NewIdleBody gives HTTP SSE bodies. Next resets the
// timer on every event; an idle upstream fails with providers.ErrStreamIdle.
type idleGeminiStream struct {
	inner   providers.GeminiStream
	timeout time.Duration

	mu       sync.Mutex
	timer    *time.Timer
	closed   bool
	timedOut bool
}

func newIdleGeminiStream(inner providers.GeminiStream, timeout time.Duration) providers.GeminiStream {
	if inner == nil || timeout <= 0 {
		return inner
	}
	s := &idleGeminiStream{inner: inner, timeout: timeout}
	s.timer = time.AfterFunc(timeout, s.expire)
	return s
}

func (s *idleGeminiStream) expire() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.timedOut = true
	s.mu.Unlock()
	_ = s.inner.Close()
}

func (s *idleGeminiStream) Next(ctx context.Context) (providers.GeminiResponse, error) {
	response, err := s.inner.Next(ctx)
	s.mu.Lock()
	timedOut := s.timedOut
	if !s.closed && s.timer != nil {
		if timedOut || err != nil {
			s.timer.Stop()
		} else {
			s.timer.Reset(s.timeout)
		}
	}
	s.mu.Unlock()
	if timedOut {
		return providers.GeminiResponse{}, fmt.Errorf("%w: upstream Gemini stream was idle for %s", providers.ErrStreamIdle, s.timeout)
	}
	return response, err
}

func (s *idleGeminiStream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
	return s.inner.Close()
}

type releaseGeminiStream struct {
	inner   providers.GeminiStream
	release func()
	once    sync.Once
}

func (s *releaseGeminiStream) Next(ctx context.Context) (providers.GeminiResponse, error) {
	if s == nil || s.inner == nil {
		return providers.GeminiResponse{}, io.EOF
	}
	response, err := s.inner.Next(ctx)
	if err != nil {
		_ = s.Close()
	}
	return response, err
}

func (s *releaseGeminiStream) Close() error {
	if s == nil {
		return nil
	}
	var err error
	s.once.Do(func() {
		if s.inner != nil {
			err = s.inner.Close()
		}
		if s.release != nil {
			s.release()
		}
	})
	return err
}

// GeminiGenerateContent routes a Gemini generateContent request to an adapter
// that explicitly implements providers.GeminiProvider. The request is never
// flattened through ChatRequest.
func (e ChatExecutor) GeminiGenerateContent(ctx context.Context, req providers.GeminiRequest, prefer, providerFilter string) (result GeminiResult, returnErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !e.providerCapabilityAvailable(providers.CapabilityGemini) {
		return result, providers.CapabilityMatrix{}.Check(providers.CapabilityGemini)
	}
	loop := e.capabilityRouteLoop(ctx, prefer, providerFilter, req.Model, false, providers.CapabilityGemini)
	defer func() { result.Routing = loop.routing.Source }()
	for loop.index < loop.attempts {
		item, err := loop.selectNext(e, req.Model)
		if err != nil {
			attempts, accountID, provider, pickErr := loop.pickFailure(err)
			return GeminiResult{AttemptCount: attempts, AccountID: accountID, Provider: provider}, pickErr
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
		model := capabilityModel(item, loop.attemptModel(item, translate.ChatRequest{Model: req.Model}))
		adapter, ok := e.Providers.Get(itemProvider(item))
		if !ok || adapter.Gemini == nil {
			release()
			continue
		}
		attemptReq := req
		attemptReq.Model = model
		started := time.Now()
		response, callErr := callGeminiProvider(ctx, adapter, item, attemptReq)
		finished := time.Now().UTC()
		latency := int(finished.Sub(started).Milliseconds())
		release()
		if callErr == nil {
			e.markOKLatency(poolID, model, latency)
			e.recordAttempt(ctx, accounts.RequestAttempt{
				AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &finished,
				RouteModel: model, Status: accounts.AttemptStatusOK, LatencyMs: &latency,
				PromptTokens: ptrInt(response.UsageMetadata.PromptTokenCount), CompletionTokens: ptrInt(response.UsageMetadata.CandidatesTokenCount),
				UsageSource: "upstream",
			})
			e.observeRouting(&loop.routing, poolID)
			e.bindSession(loop.routing, poolID)
			return GeminiResult{
				Response: response, AccountID: item.ID, Provider: loop.resultProvider(item), Model: model,
				AttemptCount: i + 1, Routing: loop.routing.Source,
			}, nil
		}
		if requestContextDone(ctx, callErr) {
			classified := ClassifyError(callErr)
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			return GeminiResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
		}
		if errors.Is(callErr, providers.ErrUnsupported) {
			classified := ClassifyError(callErr)
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			return GeminiResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
		}
		classified := e.classifyInProcessError(callErr)
		if classified.Kind == accounts.KindModelNotAvailable {
			e.handleModelAvailabilityFailure(loop.requestID, "gemini_generate", item.ID, model, classified)
		}
		e.markClassified(item.ID, classified, model)
		if loop.canFailover(classified) {
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, true)
			loop.failover(e, item)
			continue
		}
		e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
		return GeminiResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, callErr)
	}
	if loop.lastErr != nil {
		return GeminiResult{AttemptCount: loop.index, AccountID: lastAccountID(loop.excluded), Provider: loop.providerFilter}, loop.lastErr
	}
	return GeminiResult{AttemptCount: loop.index}, NewExecutionError(Classified{Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable, Code: "no_capable_account", Message: "no account supports Gemini generateContent"}, nil)
}

// GeminiStreamGenerateContent routes streamGenerateContent to the Gemini
// provider slot. The first response is prefetched before headers are returned
// so a pre-first-event failure can still fail over and the gateway never
// commits a stream that produced nothing.
func (e ChatExecutor) GeminiStreamGenerateContent(ctx context.Context, req providers.GeminiRequest, prefer, providerFilter string) (result GeminiStreamResult, returnErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !e.providerCapabilityAvailable(providers.CapabilityGemini) {
		return result, providers.CapabilityMatrix{}.Check(providers.CapabilityGemini)
	}
	loop := e.capabilityRouteLoop(ctx, prefer, providerFilter, req.Model, true, providers.CapabilityGemini)
	defer func() { result.Routing = loop.routing.Source }()
	for loop.index < loop.attempts {
		item, err := loop.selectNext(e, req.Model)
		if err != nil {
			attempts, accountID, provider, pickErr := loop.pickFailure(err)
			return GeminiStreamResult{AttemptCount: attempts, AccountID: accountID, Provider: provider}, pickErr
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
		model := capabilityModel(item, loop.attemptModel(item, translate.ChatRequest{Model: req.Model, Stream: true}))
		adapter, ok := e.Providers.Get(itemProvider(item))
		if !ok || adapter.Gemini == nil {
			release()
			continue
		}
		attemptReq := req
		attemptReq.Model = model
		started := time.Now()
		if streamHeadersCommitted(ctx) {
			release()
			return GeminiStreamResult{AttemptCount: loop.index, AccountID: item.ID, Provider: item.Provider}, errStreamHeadersCommitted
		}
		stream, callErr := callGeminiStreamProvider(ctx, adapter, item, attemptReq)
		if callErr == nil && stream == nil {
			callErr = fmt.Errorf("provider %s returned a nil Gemini stream", item.Provider)
		}
		var first providers.GeminiResponse
		if callErr == nil {
			firstCtx := ctx
			var cancel context.CancelFunc
			if e.StreamFirstByte > 0 {
				firstCtx, cancel = context.WithTimeout(ctx, e.StreamFirstByte)
			}
			first, callErr = stream.Next(firstCtx)
			if cancel != nil {
				cancel()
			}
			if callErr != nil && ctx.Err() == nil && e.StreamFirstByte > 0 && errors.Is(callErr, context.DeadlineExceeded) {
				callErr = fmt.Errorf("%w: no first Gemini event within %s", providers.ErrFirstByteTimeout, e.StreamFirstByte)
			}
			if callErr == nil && first.Candidates == nil && first.PromptFeedback == nil {
				// Empty first event is legal only if it carries model/usage metadata;
				// otherwise treat it as a failed first event so the caller gets a
				// structured error rather than a blank 200.
				if strings.TrimSpace(first.ModelVersion) == "" && first.UsageMetadata.TotalTokenCount == 0 {
					callErr = fmt.Errorf("provider %s returned an empty first Gemini event", item.Provider)
				}
			}
		}
		if callErr != nil {
			if stream != nil {
				_ = stream.Close()
			}
			release()
			if requestContextDone(ctx, callErr) {
				classified := ClassifyError(callErr)
				e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
				return GeminiStreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
			}
			if errors.Is(callErr, providers.ErrUnsupported) {
				classified := ClassifyError(callErr)
				e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
				return GeminiStreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, callErr
			}
			classified := e.classifyInProcessError(callErr)
			if classified.Kind == accounts.KindModelNotAvailable {
				e.handleModelAvailabilityFailure(loop.requestID, "gemini_stream", item.ID, model, classified)
			}
			e.markClassified(item.ID, classified, model)
			if loop.canFailover(classified) {
				e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, true)
				loop.failover(e, item)
				continue
			}
			e.recordCapabilityFailure(ctx, item, i, model, started, callErr, classified, false)
			return GeminiStreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, NewExecutionError(classified, callErr)
		}
		ttfb := int(time.Since(started).Milliseconds())
		e.markOKLatency(poolID, model, ttfb)
		headerAt := time.Now().UTC()
		e.recordAttempt(ctx, accounts.RequestAttempt{
			AttemptIndex: i, AccountID: item.ID, StartedAt: started, FinishedAt: &headerAt,
			RouteModel: model, Status: accounts.AttemptStatusOK, HTTPStatus: ptrInt(http.StatusOK), LatencyMs: &ttfb,
			PromptTokens: ptrInt(first.UsageMetadata.PromptTokenCount), CompletionTokens: ptrInt(first.UsageMetadata.CandidatesTokenCount),
			UsageSource: "upstream",
		})
		e.observeRouting(&loop.routing, poolID)
		e.bindSession(loop.routing, poolID)
		if streamHeadersCommitted(ctx) {
			_ = stream.Close()
			release()
			return GeminiStreamResult{AttemptCount: i + 1, AccountID: item.ID, Provider: item.Provider}, errStreamHeadersCommitted
		}
		wrapped := &releaseGeminiStream{
			inner:   &prefetchedGeminiStream{first: &first, inner: newIdleGeminiStream(stream, e.StreamIdle)},
			release: func() { e.releaseInFlight(loop.requestID, poolID) },
		}
		return GeminiStreamResult{
			Stream: wrapped, AccountID: item.ID, Provider: loop.resultProvider(item), Model: model,
			AttemptCount: i + 1, Routing: loop.routing.Source, TTFBMs: ttfb,
		}, nil
	}
	if loop.lastErr != nil {
		return GeminiStreamResult{AttemptCount: loop.index, AccountID: lastAccountID(loop.excluded), Provider: loop.providerFilter}, loop.lastErr
	}
	return GeminiStreamResult{AttemptCount: loop.index}, NewExecutionError(Classified{Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable, Code: "no_capable_account", Message: "no account supports Gemini generateContent"}, nil)
}
