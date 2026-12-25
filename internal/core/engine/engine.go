// Package engine owns request-scoped helpers for Spec+Hooks prepare.
// CLI2API_ENGINE is retained as a no-op env for old deploy files; prepare and
// route final pick are exclusive (no shadow DiffBodies / [route-shadow]).
package engine

import (
	"os"
	"strings"
	"sync/atomic"
)

// Mode is retained for API compatibility with older call sites and tests.
type Mode string

const (
	ModeLegacy Mode = "legacy"
	ModeShadow Mode = "shadow"
	ModeV2     Mode = "v2"
)

var global atomic.Value // Mode

func init() {
	Refresh()
}

// Refresh re-reads CLI2API_ENGINE but does not change runtime behavior —
// Select / Global / ForProvider always resolve to ModeV2.
func Refresh() {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("CLI2API_ENGINE")))
	switch Mode(raw) {
	case ModeShadow, ModeV2, ModeLegacy:
		global.Store(Mode(raw))
	default:
		global.Store(ModeLegacy)
	}
}

// Global always returns ModeV2 (exclusive Spec+Hooks / SelectStateful era).
func Global() Mode {
	_ = global.Load()
	return ModeV2
}

// ForProvider always returns ModeV2. Per-provider ENGINE overrides are ignored.
func ForProvider(provider string) Mode {
	_ = provider
	return ModeV2
}

// Select always returns ModeV2. CLI2API_ENGINE_PCT is ignored.
func Select(provider, requestID string) Mode {
	_ = provider
	_ = requestID
	return ModeV2
}
