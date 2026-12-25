package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/core/reqtiming"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type chatHTTPError = executor.PrepareError

// ensureRequestTiming reuses the sample created by server middleware so the
// measurement includes auth and routing. Direct handler callers (including
// focused tests) still get a request-local fallback.
func ensureRequestTiming(r *http.Request) (*reqtiming.Sample, *http.Request) {
	if r == nil {
		return reqtiming.New(time.Now().UTC()), r
	}
	if timing := reqtiming.FromContext(r.Context()); timing != nil {
		return timing, r
	}
	timing := reqtiming.New(time.Now().UTC())
	return timing, r.WithContext(reqtiming.With(r.Context(), timing))
}

type Execution struct {
	Context            context.Context
	RequestID          string
	Started            time.Time
	Timing             *reqtiming.Sample
	Request            translate.ChatRequest
	NativeRequest      *translate.NativeResponsesRequest
	UseNativeResponses bool
	// RequireNativeResponses marks a Responses request whose body the chat form
	// cannot carry. Only then may native capability restrict routing candidates.
	RequireNativeResponses bool
	// UseNativeResponsesBridge marks an Anthropic request converted directly to
	// a Responses request. The executor uses NativeResponsesNonStreamOnly /
	// ChatStreamProxyNativeOnly with NativeRequest; it never falls back to chat.
	UseNativeResponsesBridge bool
	// UseNativeAnthropicBridge marks a Responses request converted directly to
	// an Anthropic Messages request. NativeAnthropicRaw is the converted body.
	UseNativeAnthropicBridge bool
	NativeAnthropicRaw       []byte
	PublicModel              string
	ProviderFilter           string
	Prefer                   string
	// ResponseToolNames restores namespaced Responses tool identities on the
	// reply. Gateway-local: it is never handed to the executor or a provider.
	ResponseToolNames map[string]translate.ResponseToolName
	// ToolNames maps the portable upstream function name back to the original
	// client declaration. It is request-local and never persisted.
	ToolNames map[string]string
}

func (h *Handler) PrepareNativeResponsesExecution(r *http.Request, native *translate.NativeResponsesRequest, compat translate.ChatRequest) (Execution, error) {
	if native == nil {
		return Execution{}, &chatHTTPError{Status: http.StatusBadRequest, Code: "invalid_request", Message: "responses request required"}
	}
	return h.prepareExecution(r, compat, native)
}

func (h *Handler) PrepareChatExecution(r *http.Request, request translate.ChatRequest) (Execution, error) {
	return h.prepareExecution(r, request, nil)
}

func (h *Handler) prepareExecution(r *http.Request, request translate.ChatRequest, native *translate.NativeResponsesRequest) (Execution, error) {
	var identity auth.Identity
	if r != nil {
		identity = h.requestIdentity(r)
	}
	// Upstream function-name constraints are stricter than the client's JSON
	// schema. Rewrite once here, before any adapter, and keep the reverse map
	// for the response. The native Responses path keeps its original body and
	// uses its own namespace restore map.
	toolNames := translate.SanitizeChatToolNames(&request)
	sessionHeader := ""
	prefer := ""
	ctx := context.Background()
	if r != nil {
		sessionHeader = r.Header.Get("X-CLI2API-Session")
		prefer = h.requestedAccount(r)
		ctx = executor.WithClientUserAgent(r.Context(), r.Header.Get("User-Agent"))
		ctx = executor.WithCodexClientHeaders(ctx, r.Header)
	}
	var logs executor.RequestStarter
	if h != nil && h.Logs != nil {
		logs = h.Logs
	} else if h != nil && h.Recorder != nil {
		logs = h.Recorder
	}
	var modelContexts executor.ModelContextStore
	if h != nil {
		modelContexts = h.ModelContexts
	}
	var catalogs executor.CatalogPreparer
	if h != nil {
		catalogs = h.Catalogs
	}
	var aggregations executor.AggregationResolver
	if h != nil {
		aggregations = h.Aggregations
	}
	timing := reqtiming.FromContext(ctx)
	var requestStarted time.Time
	if timing != nil {
		requestStarted = timing.ReceivedAt()
	}
	got, err := h.Executor.Prepare(executor.PrepareInput{
		Context:       ctx,
		Now:           requestStarted,
		Request:       request,
		NativeRequest: native,
		Identity:      identity,

		PreferAccount:     prefer,
		SessionHeader:     sessionHeader,
		ConversationID:    ConversationIDFromContext(ctx),
		CrossProviderPool: h.crossProviderPoolOn(),
		ModelAggregation:  identity.ModelAggregation,
		ModelContexts:     modelContexts,
		Catalogs:          catalogs,
		Aggregations:      aggregations,
		Logs:              logs,
	})
	if err != nil {
		return Execution{}, err
	}
	return Execution{
		Context:       got.Context,
		RequestID:     got.RequestID,
		Started:       got.Started,
		Timing:        timing,
		Request:       got.Request,
		NativeRequest: got.NativeRequest,
		PublicModel:   got.PublicModel,

		ProviderFilter: got.ProviderFilter,
		Prefer:         got.Prefer,
		ToolNames:      toolNames,
	}, nil
}

func writeChatHTTPError(w http.ResponseWriter, err error) {
	var requestErr *chatHTTPError
	if errors.As(err, &requestErr) {
		writeErr(w, requestErr.Status, requestErr.Code, requestErr.Message)
		return
	}
	WriteClassifiedErr(w, err)
}
