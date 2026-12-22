package gateway

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
)

// CatalogQuery loads the public /v1/models display catalog. Gateway must not
// import store or the runtime manager; app injects the catalog fetch path.
type CatalogQuery func(refresh bool, accountID string) ([]map[string]any, error)

type Handler struct {
	Executor          executor.ChatExecutor
	Pool              *executor.Pool
	Recorder          *applogs.RequestRecorder
	ModelContexts     executor.ModelContextStore
	Catalogs          executor.CatalogPreparer
	Aggregations      executor.AggregationResolver
	Logs              executor.RequestStarter
	CrossProviderPool *atomic.Bool
	Models            CatalogQuery
	CatalogStatus     func() map[string]any
	RequestedAccount  func(*http.Request) string
	FilterModels      func(*http.Request, []map[string]any) []map[string]any
	DecorateModels    func(*http.Request, []map[string]any) []map[string]any
	// MergeAggregationModels folds logical aggregation models into /v1/models.
	// Injected by app so gateway does not import control/store.
	MergeAggregationModels func(context.Context, []map[string]any) []map[string]any
	// AggregationKeyModels builds the provider-neutral list for a key with
	// model aggregation on: configured logical model-pool entries only.
	AggregationKeyModels func(context.Context, *http.Request, []map[string]any) []map[string]any
	// AfterAccountUse is an optional non-blocking quota invalidation hook. It
	// runs after the response/stream finishes, never on receipt of SSE headers.
	AfterAccountUse func(accountID, publicModel string)
	// OnRequest is an optional non-blocking activity hook invoked at the start
	// of a valid inference request. Health checks and model-list reads do not
	// call it; the idle self-test uses it to detect real traffic.
	OnRequest func()
	// KeyLimits caps concurrent chat requests per named API key. Nil means
	// unlimited, which tests and the console chat path rely on.
	KeyLimits *KeyInFlight
	// MaxRequestBodyBytes bounds the wire body of chat/messages/responses
	// requests. Zero keeps the historical 64 MiB default.
	MaxRequestBodyBytes int64
	// MaxInflatedBodyBytes bounds the decompressed size of gzip bodies. Zero
	// falls back to MaxRequestBodyBytes.
	MaxInflatedBodyBytes int64
}

func (h *Handler) noteRequest() {
	if h != nil && h.OnRequest != nil {
		h.OnRequest()
	}
}

func (h *Handler) maxRequestBodyBytes() int64 {
	if h != nil && h.MaxRequestBodyBytes > 0 {
		return h.MaxRequestBodyBytes
	}
	return maxChatRequestBytes
}

func (h *Handler) maxInflatedBodyBytes() int64 {
	if h != nil && h.MaxInflatedBodyBytes > 0 {
		return h.MaxInflatedBodyBytes
	}
	return h.maxRequestBodyBytes()
}

func (h *Handler) requestIdentity(r *http.Request) auth.Identity {
	if r == nil {
		return auth.Identity{Kind: auth.KindNone}
	}
	identity, ok := auth.IdentityFrom(r.Context())
	if ok {
		return identity
	}
	return auth.Identity{Kind: auth.KindNone}
}

func (h *Handler) requestedAccount(r *http.Request) string {
	if h != nil && h.RequestedAccount != nil {
		return h.RequestedAccount(r)
	}
	return ""
}

func (h *Handler) crossProviderPoolOn() bool {
	return h != nil && h.CrossProviderPool != nil && h.CrossProviderPool.Load()
}
