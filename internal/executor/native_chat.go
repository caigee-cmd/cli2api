package executor

import (
	"context"
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// RawRequest is the request-scoped original client body plus the public
// protocol it arrived on. One envelope replaces the old per-protocol context
// keys, so a provider can ask "do I have a native body for this wire?" without
// knowing which gateway handler stored it. It is read-only and never persisted.
type RawRequest struct {
	Protocol string
	Body     json.RawMessage
}

type rawRequestKey struct{}

func WithRawRequest(ctx context.Context, protocol string, raw json.RawMessage) context.Context {
	if len(raw) == 0 {
		return ctx
	}
	return context.WithValue(ctx, rawRequestKey{}, RawRequest{Protocol: protocol, Body: raw})
}

func rawRequestFromContext(ctx context.Context) (RawRequest, bool) {
	if ctx == nil {
		return RawRequest{}, false
	}
	request, ok := ctx.Value(rawRequestKey{}).(RawRequest)
	return request, ok && len(request.Body) > 0
}

func rawBodyFromContext(ctx context.Context, protocol string) json.RawMessage {
	request, ok := rawRequestFromContext(ctx)
	if !ok || request.Protocol != protocol {
		return nil
	}
	return request.Body
}

// rawChatBodyFromContext and rawAnthropicBodyFromContext keep call sites
// readable while the single envelope remains the only storage.
func rawChatBodyFromContext(ctx context.Context) json.RawMessage {
	return rawBodyFromContext(ctx, translate.ClientProtocolChat)
}

func rawAnthropicBodyFromContext(ctx context.Context) json.RawMessage {
	return rawBodyFromContext(ctx, translate.ClientProtocolAnthropic)
}
