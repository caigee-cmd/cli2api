package executor

import (
	"context"
	"sync"
)

type streamRouteHintKey struct{}

// StreamRouteHint holds the account/provider the executor has already picked
// for an in-flight stream attempt. The gateway reads it from setStreamHeaders
// so a heartbeat that commits before ChatStreamProxy returns can still send
// X-CLI2API-Account and X-CLI2API-Provider.
//
// HeadersCommitted is set when the gateway's SSE heartbeat (or an early
// WriteHeader) has already flushed 200 to the client. After that point
// ChatStreamProxy must not failover to another account: bytes are on the
// wire and a fresh upstream attempt would be a from-scratch retry on a
// committed response.
type StreamRouteHint struct {
	mu               sync.Mutex
	accountID        string
	provider         string
	headersCommitted bool
}

func (h *StreamRouteHint) Set(accountID, provider string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// Once the gateway has flushed SSE headers, the account identity on the
	// wire is fixed. Later failover picks must not rewrite the hint or the
	// client would see account B under account A's committed headers.
	if h.headersCommitted {
		return
	}
	h.accountID = accountID
	h.provider = provider
}

func (h *StreamRouteHint) Get() (accountID, provider string) {
	if h == nil {
		return "", ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.accountID, h.provider
}

// MarkHeadersCommitted records that the client already received the SSE
// response head (heartbeat early-commit or Adopt path that wrote headers).
func (h *StreamRouteHint) MarkHeadersCommitted() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.headersCommitted = true
	h.mu.Unlock()
}

// HeadersCommitted reports whether the client response head is already on
// the wire for this stream request.
func (h *StreamRouteHint) HeadersCommitted() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.headersCommitted
}

func WithStreamRouteHint(ctx context.Context, hint *StreamRouteHint) context.Context {
	if ctx == nil || hint == nil {
		return ctx
	}
	return context.WithValue(ctx, streamRouteHintKey{}, hint)
}

func noteStreamRoute(ctx context.Context, accountID, provider string) {
	if ctx == nil {
		return
	}
	hint, _ := ctx.Value(streamRouteHintKey{}).(*StreamRouteHint)
	if hint == nil {
		return
	}
	hint.Set(accountID, provider)
}

// streamHeadersCommitted is true when the gateway already flushed SSE
// headers for this request. Failover after that point is forbidden.
func streamHeadersCommitted(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	hint, _ := ctx.Value(streamRouteHintKey{}).(*StreamRouteHint)
	return hint.HeadersCommitted()
}
