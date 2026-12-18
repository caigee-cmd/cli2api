package transport_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/transport"
)

func TestReplayableBodySmall(t *testing.T) {
	raw := []byte(`{"a":1}`)
	b, err := transport.NewReplayableBody(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	got, _ := io.ReadAll(b)
	if !bytes.Equal(got, raw) {
		t.Fatalf("got %s", got)
	}
	r2, err := b.Replay()
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()
	again, _ := io.ReadAll(r2)
	if !bytes.Equal(again, raw) {
		t.Fatalf("replay %s", again)
	}
}

func TestClientWithBasePreservesRedirectAndTimeout(t *testing.T) {
	base := &http.Client{
		Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	got, err := transport.Default().ClientWithBase(base, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Timeout != base.Timeout {
		t.Fatalf("timeout=%v", got.Timeout)
	}
	if got.CheckRedirect == nil {
		t.Fatal("CheckRedirect dropped")
	}
}

func TestEffectiveProxy(t *testing.T) {
	if transport.EffectiveProxy("", "http://g:1") != "http://g:1" {
		t.Fatal("global")
	}
	if transport.EffectiveProxy("direct", "http://g:1") != "direct" {
		t.Fatal("account")
	}
}

func TestStreamClientHeaderTimeout(t *testing.T) {
	got, err := transport.Default().StreamClient(7*time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Timeout != 0 {
		t.Fatalf("Client.Timeout must stay 0 for SSE, got %v", got.Timeout)
	}
	tr, ok := got.Transport.(*http.Transport)
	if !ok || tr == nil || tr.ResponseHeaderTimeout != 7*time.Second {
		t.Fatalf("ResponseHeaderTimeout=%v ok=%v", tr, ok)
	}
}

func TestReplayableBodySpill(t *testing.T) {
	big := strings.Repeat("x", (1<<20)+100)
	b, err := transport.NewReplayableBody(strings.NewReader(big), int64(len(big)))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.Size() != int64(len(big)) {
		t.Fatalf("size=%d", b.Size())
	}
}
