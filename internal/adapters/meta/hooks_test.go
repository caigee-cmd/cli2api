package meta

import (
	"bytes"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
)

func TestPrepareBodyStaysIdentityUnderV2(t *testing.T) {
	t.Setenv("CLI2API_ENGINE", "v2")
	engine.Refresh()
	t.Cleanup(engine.Refresh)

	src := []byte(`{"model":"m","messages":[]}`)
	got, trace, err := PrepareBody(src)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, src) || len(trace) != 0 || len(TransformIDs()) != 0 {
		t.Fatalf("meta must stay typed_builder identity under v2")
	}
	if Identity() == nil || Identity().Reason == "" {
		t.Fatal("meta must declare Identity contract")
	}
}
