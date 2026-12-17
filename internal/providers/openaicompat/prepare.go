package openaicompat

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// PrepareBody is the Spec+Hooks []byte surface: sanitize gateway-only fields
// and force SSE without rewriting the client model (account routing owns that).
func PrepareBody(src []byte) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	translate.SanitizeOpenAIWireMessages(obj)
	policy.ForceStreamTrue("openaicompat", obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}
