package engine

import (
	"context"
	"strings"
)

type requestIDKey struct{}

// WithRequestID stores the gateway/executor request id for Select / prepare seams.
func WithRequestID(ctx context.Context, id string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFromContext returns the id stored by WithRequestID, or "".
func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// SelectContext is Select(provider, RequestIDFromContext(ctx)).
func SelectContext(ctx context.Context, provider string) Mode {
	return Select(provider, RequestIDFromContext(ctx))
}
