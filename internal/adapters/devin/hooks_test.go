package devin

import (
	"bytes"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
)

func TestPrepareBodyStaysIdentityUnderV2(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	src := []byte(`{"model":"m","stream":false}`)
	got, trace, err := PrepareBody(src)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, src) {
		t.Fatalf("devin PrepareBody must stay identity under v2\ngot=%s\nwant=%s", got, src)
	}
	if len(trace) != 0 {
		t.Fatalf("identity prepare must not emit transform trace: %v", trace)
	}
	if len(TransformIDs()) != 0 {
		t.Fatal("devin TransformIDs must stay empty")
	}
	if Identity() == nil || Identity().Reason == "" {
		t.Fatal("devin must declare Identity contract")
	}
}
