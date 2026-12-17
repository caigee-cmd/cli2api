package transport_test

import (
	"bytes"
	"io"
	"strings"
	"testing"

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

func TestEffectiveProxy(t *testing.T) {
	if transport.EffectiveProxy("", "http://g:1") != "http://g:1" {
		t.Fatal("global")
	}
	if transport.EffectiveProxy("direct", "http://g:1") != "direct" {
		t.Fatal("account")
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
