package transport

import (
	"net/http"

	"github.com/caigee-cmd/cli2api/internal/core/tracectx"
)

// traceRoundTripper injects a W3C traceparent from the request context into
// every outbound gateway call. Providers that already set their own
// traceparent are left untouched.
type traceRoundTripper struct {
	base http.RoundTripper
}

func (t traceRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(tracectx.InjectHTTP(req))
}

// UnwrapRoundTripper returns the underlying RoundTripper so callers that need
// the concrete proxy transport (tests, diagnostics) can inspect it without
// losing the trace decorator in production.
func UnwrapRoundTripper(rt http.RoundTripper) http.RoundTripper {
	if wrapped, ok := rt.(traceRoundTripper); ok {
		return wrapped.base
	}
	return rt
}

func withTrace(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	if _, ok := rt.(traceRoundTripper); ok {
		return rt
	}
	return traceRoundTripper{base: rt}
}
