package executor

import (
	"context"
	"encoding/json"
)

// rawChatBodyKey carries the client's original /v1/chat/completions body into
// the provider attempt. It is request-scoped and read-only; providers that do
// not implement NativeChat ignore it.
type rawChatBodyKey struct{}

func WithRawChatBody(ctx context.Context, raw json.RawMessage) context.Context {
	if len(raw) == 0 {
		return ctx
	}
	return context.WithValue(ctx, rawChatBodyKey{}, raw)
}

func rawChatBodyFromContext(ctx context.Context) json.RawMessage {
	if ctx == nil {
		return nil
	}
	raw, _ := ctx.Value(rawChatBodyKey{}).(json.RawMessage)
	return raw
}

// rawAnthropicBodyKey carries the client's original /v1/messages body into the
// provider attempt. It is request-scoped and read-only; providers that do not
// implement NativeAnthropic ignore it.
type rawAnthropicBodyKey struct{}

func WithRawAnthropicBody(ctx context.Context, raw json.RawMessage) context.Context {
	if len(raw) == 0 {
		return ctx
	}
	return context.WithValue(ctx, rawAnthropicBodyKey{}, raw)
}

func rawAnthropicBodyFromContext(ctx context.Context) json.RawMessage {
	if ctx == nil {
		return nil
	}
	raw, _ := ctx.Value(rawAnthropicBodyKey{}).(json.RawMessage)
	return raw
}
