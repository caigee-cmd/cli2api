package transport

import (
	"net/http"
	"sync"
	"time"
)

// Shared keep-alive pool for egress. Go's default MaxIdleConnsPerHost is 2;
// personal multi-account gateways open far more concurrent upstream turns.
var (
	sharedOnce sync.Once
	sharedRT   http.RoundTripper

	defaultFactoryOnce sync.Once
	defaultFactory     *Factory
)

// SharedRoundTripper returns the process-wide keep-alive RoundTripper.
func SharedRoundTripper() http.RoundTripper {
	sharedOnce.Do(func() {
		sharedRT = cloneKeepAliveTransport(http.DefaultTransport)
	})
	return sharedRT
}

// CloneTransport returns a private *http.Transport with the shared keep-alive
// sizing. Callers that need ResponseHeaderTimeout (SSE streams) use this
// instead of mutating the process-wide pool.
func CloneTransport() *http.Transport {
	return cloneKeepAliveTransport(SharedRoundTripper())
}

func cloneKeepAliveTransport(rt http.RoundTripper) *http.Transport {
	if t, ok := rt.(*http.Transport); ok && t != nil {
		cloned := t.Clone()
		cloned.MaxIdleConns = 256
		cloned.MaxIdleConnsPerHost = 64
		cloned.IdleConnTimeout = 90 * time.Second
		cloned.ForceAttemptHTTP2 = true
		return cloned
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok || base == nil {
		return &http.Transport{
			MaxIdleConns:        256,
			MaxIdleConnsPerHost: 64,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
		}
	}
	cloned := base.Clone()
	cloned.MaxIdleConns = 256
	cloned.MaxIdleConnsPerHost = 64
	cloned.IdleConnTimeout = 90 * time.Second
	cloned.ForceAttemptHTTP2 = true
	return cloned
}

// Default returns the process-wide egress Factory (D7/D10 production entry).
func Default() *Factory {
	defaultFactoryOnce.Do(func() {
		defaultFactory = NewFactory()
	})
	return defaultFactory
}
