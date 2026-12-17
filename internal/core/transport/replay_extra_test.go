package transport_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

func TestReplayableBodySpillReplay(t *testing.T) {
	raw := []byte(strings.Repeat("z", (1<<20)+500))
	b, err := transport.NewReplayableBody(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if b.Size() != int64(len(raw)) {
		t.Fatalf("size = %d, want %d", b.Size(), len(raw))
	}
	first, err := io.ReadAll(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, raw) {
		t.Fatalf("spill read mismatch: got %d bytes", len(first))
	}

	r2, err := b.Replay()
	if err != nil {
		t.Fatalf("replay spilled body: %v", err)
	}
	defer r2.Close()
	again, err := io.ReadAll(r2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, raw) {
		t.Fatalf("spill replay mismatch: got %d bytes", len(again))
	}
}

func TestReplayableBodyUnknownSizeSpills(t *testing.T) {
	raw := []byte("unknown-size-body")
	// knownSize < 0 forces the temp-file spill path.
	b, err := transport.NewReplayableBody(bytes.NewReader(raw), -1)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	if b.Size() != int64(len(raw)) {
		t.Fatalf("size = %d, want %d", b.Size(), len(raw))
	}
	got, err := io.ReadAll(b)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("unknown-size read = %q", got)
	}
	r2, err := b.Replay()
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	again, _ := io.ReadAll(r2)
	if !bytes.Equal(again, raw) {
		t.Fatalf("unknown-size replay = %q", again)
	}
}

func TestFactoryClient(t *testing.T) {
	f := transport.NewFactory()
	c, err := f.Client("")
	if err != nil {
		t.Fatalf("default client: %v", err)
	}
	if c == nil {
		t.Fatal("default client must be non-nil")
	}
	// Empty proxy keeps the shared base client (nil Transport means
	// http.DefaultTransport), so only the proxied path must attach one.
	c2, err := f.Client("http://127.0.0.1:8080")
	if err != nil {
		t.Fatalf("proxy client: %v", err)
	}
	if c2 == nil || c2.Transport == nil {
		t.Fatal("proxy client should carry a transport")
	}

	// Nil receiver is handled: Client lazily builds a factory.
	var nilFactory *transport.Factory
	c3, err := nilFactory.Client("")
	if err != nil {
		t.Fatalf("nil receiver client: %v", err)
	}
	if c3 == nil {
		t.Fatal("nil receiver must still return a client")
	}
}
