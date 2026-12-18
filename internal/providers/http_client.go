package providers

import (
	"net/http"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

// Shared keep-alive pool is owned by core/transport (D7/D10). Providers keep
// these helpers so call sites stay stable while egress converges on Factory.
var (
	defaultClientOnce sync.Once
	defaultClient     *http.Client
)

func sharedHTTPTransport() http.RoundTripper {
	return transport.SharedRoundTripper()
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
	return transport.CloneTransport()
}
