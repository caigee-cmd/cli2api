package engine

import (
	"context"
	"encoding/json"
)

// ReplaceMapContents clears dst and copies every key from src.
func ReplaceMapContents(dst, src map[string]any) {
	if dst == nil || src == nil {
		return
	}
	for k := range dst {
		delete(dst, k)
	}
	for k, v := range src {
		dst[k] = v
	}
}

// UnmarshalIntoMap decodes JSON object bytes into dst (replacing contents).
func UnmarshalIntoMap(dst map[string]any, raw []byte) error {
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	ReplaceMapContents(dst, decoded)
	return nil
}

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
