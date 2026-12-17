package providers

import (
	"net/http"
	"sync"
	"time"
)

// Shared keep-alive pool for in-process provider HTTP. Go's default
// MaxIdleConnsPerHost is 2; personal multi-account gateways open far more
// concurrent upstream turns than that.
var (
	sharedTransportOnce sync.Once
	sharedTransport     http.RoundTripper
	defaultClientOnce   sync.Once
	defaultClient       *http.Client
)

func sharedHTTPTransport() http.RoundTripper {
	sharedTransportOnce.Do(func() {
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok || base == nil {
			sharedTransport = http.DefaultTransport
			return
		}
		cloned := base.Clone()
		cloned.MaxIdleConns = 256
		cloned.MaxIdleConnsPerHost = 64
		cloned.IdleConnTimeout = 90 * time.Second
		cloned.ForceAttemptHTTP2 = true
		sharedTransport = cloned
	})
	return sharedTransport
}

// NewHTTPClient returns an upstream client that reuses the shared transport.
// timeout 0 means no whole-call deadline (streaming / long chat).
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: sharedHTTPTransport()}
}

// DefaultHTTPClient is the process-wide zero-timeout client on the shared
// keep-alive pool. Use it instead of http.DefaultClient so nil-client
// fallbacks still reuse idle connections (DefaultClient caps at 2 per host).
func DefaultHTTPClient() *http.Client {
	defaultClientOnce.Do(func() {
		defaultClient = NewHTTPClient(0)
	})
	return defaultClient
}

// NewHTTPClientWithRedirect is NewHTTPClient plus a custom CheckRedirect.
func NewHTTPClientWithRedirect(timeout time.Duration, checkRedirect func(*http.Request, []*http.Request) error) *http.Client {
	return &http.Client{
		Timeout:       timeout,
		Transport:     sharedHTTPTransport(),
		CheckRedirect: checkRedirect,
	}
}

// CloneSharedTransport returns a private *http.Transport with the same
// keep-alive sizing as the shared pool. Callers that need ResponseHeaderTimeout
// or other per-client dial settings use this instead of DefaultTransport.
func CloneSharedTransport() *http.Transport {
	rt := sharedHTTPTransport()
	if t, ok := rt.(*http.Transport); ok && t != nil {
		return t.Clone()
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
