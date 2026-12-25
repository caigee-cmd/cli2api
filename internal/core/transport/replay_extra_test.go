package transport_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

func TestFactoryClient(t *testing.T) {
	f := transport.NewFactory()
	c, err := f.ClientWithBase(nil, "")
	if err != nil {
		t.Fatalf("default client: %v", err)
	}
	if c == nil {
		t.Fatal("default client must be non-nil")
	}
	// Empty proxy keeps the shared base client (nil Transport means
	// http.DefaultTransport), so only the proxied path must attach one.
	c2, err := f.ClientWithBase(nil, "http://127.0.0.1:8080")
	if err != nil {
		t.Fatalf("proxy client: %v", err)
	}
	if c2 == nil || c2.Transport == nil {
		t.Fatal("proxy client should carry a transport")
	}

	// Nil receiver is handled: ClientWithBase lazily builds a factory.
	var nilFactory *transport.Factory
	c3, err := nilFactory.ClientWithBase(nil, "")
	if err != nil {
		t.Fatalf("nil receiver client: %v", err)
	}
	if c3 == nil {
		t.Fatal("nil receiver must still return a client")
	}
}
