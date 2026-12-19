package custom

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

// withCustomBaseDialGuard rejects dials to link-local / multicast /
// unspecified addresses so a hostname that DNS-rebounds to cloud metadata
// cannot receive Authorization headers. RFC1918 and loopback stay allowed
// (admin LAN gateways such as Ollama).
func withCustomBaseDialGuard(base *http.Client) *http.Client {
	if base == nil {
		return http.DefaultClient
	}
	client := *base
	raw := transport.UnwrapRoundTripper(base.Transport)
	tr, ok := raw.(*http.Transport)
	if !ok || tr == nil {
		return &client
	}
	cloned := tr.Clone()
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	if cloned.DialContext != nil {
		prev := cloned.DialContext
		cloned.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if err := checkCustomBaseDialAddress(address); err != nil {
				return nil, err
			}
			return prev(ctx, network, address)
		}
	} else {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			return checkCustomBaseDialAddress(address)
		}
		cloned.DialContext = dialer.DialContext
	}
	client.Transport = cloned
	return &client
}

func checkCustomBaseDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return fmt.Errorf("custom base dial address %q is not an IP address", address)
	}
	if ip.IsLoopback() {
		return nil
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return fmt.Errorf("custom base dial to %s is blocked", ip.String())
	}
	return nil
}