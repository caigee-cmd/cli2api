// Package policy is a compatibility facade for invent-shadow helpers that now
// live in internal/core/policy (trichrome merge). Call sites may keep importing
// this package; new code should prefer core/policy directly.
package policy

import (
	"encoding/json"

	core "github.com/caigee-cmd/cli2api/internal/core/policy"
)

const ClassInvent = core.ClassInvent

type InventEvent = core.InventEvent

func ShadowInvent() bool   { return core.ShadowInvent() }
func RefreshShadowInvent() { core.RefreshShadowInvent() }
func LogInvent(provider, field, source, value string) {
	core.LogInvent(provider, field, source, value)
}
func DiffOutboundBodies(provider string, live, clientOnly []byte) {
	core.DiffOutboundBodies(provider, live, clientOnly)
}
func ForceStreamTrue(provider string, body map[string]any) {
	core.ForceStreamTrue(provider, body)
}
func ForceStreamTrueRaw(provider string, fields map[string]json.RawMessage) {
	core.ForceStreamTrueRaw(provider, fields)
}
func RecentInvent() []InventEvent { return core.RecentInvent() }
func ResetInvent()                { core.ResetInvent() }
