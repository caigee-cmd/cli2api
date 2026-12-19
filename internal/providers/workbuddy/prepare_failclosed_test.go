package workbuddy

import (
	"context"
	"testing"
)

func TestPrepareBodyObjDoesNotLegacyFallbackWhenEngineReturnsFalse(t *testing.T) {
	prev := loadEnginePrepare()
	t.Cleanup(func() { SetEnginePrepare(prev) })

	SetEnginePrepare(func(ctx context.Context, body map[string]any) bool {
		body["seam"] = true
		return false
	})
	body := map[string]any{"model": "m", "stream": false}
	prepareBodyObj(context.Background(), body)
	if body["seam"] != true {
		t.Fatal("installed seam must still run")
	}
	if body["stream"] != false {
		t.Fatalf("legacy must not re-apply after seam false: stream=%v", body["stream"])
	}
}
