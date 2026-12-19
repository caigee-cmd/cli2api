package openaicompat

import (
	"context"
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// PrepareBody is the Spec+Hooks []byte surface: sanitize gateway-only fields
// and force SSE without rewriting the client model (account routing owns that).
// Always returns the legacy mutation; adapters compare against this reference.
func PrepareBody(src []byte) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	prepareBodyObjLegacy(obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

// PrepareLive applies ENGINE-aware prepare for callers that already hold a
// marshaled OpenAI chat body (custom / native raw paths).
func PrepareLive(ctx context.Context, src []byte) []byte {
	return engine.MaybePrepareJSON(ctx, "openaicompat", src, func(m map[string]any) bool {
		if fn := loadEnginePrepare(); fn != nil {
			return fn(ctx, m)
		}
		return false
	})
}

func prepareBodyObjLegacy(obj map[string]any) {
	translate.SanitizeOpenAIWireMessages(obj)
	policy.ForceStreamTrue("openaicompat", obj)
}
