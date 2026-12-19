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

// UnwrapTransport exposes the concrete egress transport behind the trace and
// dial-guard decorators for diagnostics and transport-level tests.
func UnwrapTransport(rt http.RoundTripper) http.RoundTripper {
	for {
		rt = transport.UnwrapRoundTripper(rt)
		unwrapper, ok := rt.(interface{ UnwrapRoundTripper() http.RoundTripper })
		if !ok {
			return rt
		}
		next := unwrapper.UnwrapRoundTripper()
		if next == nil || next == rt {
			return rt
		}
		rt = next
	}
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

// NewVersionFeedHTTPClient is the shared npm registry client for versionfeed
// Register sites: 8s timeout, no redirect follow, public-IP dial pin.
func NewVersionFeedHTTPClient() *http.Client {
	return ApplyCloudDialGuard(NewHTTPClientWithRedirect(8*time.Second, func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}))
}
