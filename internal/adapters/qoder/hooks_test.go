package qoder

import (
	"bytes"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
)

func TestPrepareBodyStaysIdentityUnderV2(t *testing.T) {
	// typed_builder providers must not invent OpenAI-style transforms when
	// ENGINE=v2; outbound bodies stay rebuilt by providers/qoder builders.
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	src := []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	got, trace, err := PrepareBody(src)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, src) {
		t.Fatalf("typed_builder PrepareBody must stay identity under v2\ngot=%s\nwant=%s", got, src)
	}
	if len(trace) != 0 {
		t.Fatalf("identity prepare must not emit transform trace: %v", trace)
	}
	if len(TransformIDs()) != 0 {
		t.Fatal("qoder TransformIDs must stay empty")
	}
	if Identity() == nil || Identity().Builder == "" {
		t.Fatal("qoder must declare typed_builder Identity")
	}
}
