package engine

import (
	"encoding/json"
	"log"
)

// DiffBodies logs top-level key divergence (W11 G5). Returns mismatched key count.
func DiffBodies(provider string, live, v2 []byte) int {
	liveMap := map[string]any{}
	v2Map := map[string]any{}
	_ = json.Unmarshal(live, &liveMap)
	_ = json.Unmarshal(v2, &v2Map)
	mismatch := 0
	seen := map[string]struct{}{}
	for k := range liveMap {
		seen[k] = struct{}{}
	}
	for k := range v2Map {
		seen[k] = struct{}{}
	}
	for k := range seen {
		lb, _ := json.Marshal(liveMap[k])
		vb, _ := json.Marshal(v2Map[k])
		if string(lb) != string(vb) {
			mismatch++
			log.Printf("[engine-shadow] provider=%s field=%s live_only_or_diverged", provider, k)
		}
	}
	return mismatch
}
