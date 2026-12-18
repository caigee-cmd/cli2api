package engine

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
)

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
// returns false so the caller may run prepareBodyObjLegacy.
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
