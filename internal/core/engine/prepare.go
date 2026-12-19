package engine

import (
	"context"
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
)

// MaybePrepareJSON runs prepare on a decoded object (exclusive Spec+Hooks
// path). prepare should return true when it handled the map (same contract as
// providers' SetEnginePrepare seams). Empty / non-object payloads are returned
// unchanged.
func MaybePrepareJSON(ctx context.Context, provider string, payload []byte, prepare func(map[string]any) bool) []byte {
	_ = ctx
	_ = provider
	if prepare == nil || len(payload) == 0 {
		return payload
	}
	var obj map[string]any
	if err := json.Unmarshal(payload, &obj); err != nil || obj == nil {
		return payload
	}
	if !prepare(obj) {
		return payload
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return payload
	}
	return out
}

// LegacyPrepare is the provider's legacy []byte prepare (error fallback only).
type LegacyPrepare func(src []byte) []byte

// ApplyOutboundJSON runs Spec+Hooks prepare for a []byte OpenAI-style body
// (exclusive). On transform error, falls back to legacy when provided.
func ApplyOutboundJSON(ctx context.Context, provider string, src []byte, transformIDs []string, legacy LegacyPrepare) ([]byte, []policy.TraceEntry, error) {
	_ = ctx
	_ = provider
	out, trace, err := policy.ApplyJSON(src, transformIDs)
	if err != nil {
		if legacy != nil {
			return legacy(src), nil, err
		}
		return src, nil, err
	}
	return out, trace, nil
}

// ApplyOutboundMap is the map-path Spec+Hooks entry used by live chat seams
// (exclusive). Returns true when transforms applied in place. On failure
// returns false; callers with an installed seam must fail closed (not run
// prepareBodyObjLegacy). The legacy parameter is retained for API compatibility
// and ignored.
func ApplyOutboundMap(ctx context.Context, provider string, dst map[string]any, transformIDs []string, legacy LegacyPrepare) bool {
	_ = ctx
	_ = provider
	_ = legacy
	if dst == nil {
		return false
	}
	_, _, err := policy.Apply(dst, transformIDs)
	return err == nil
}
