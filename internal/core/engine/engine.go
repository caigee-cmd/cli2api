// Package engine selects legacy | shadow | v2 per request (W11 / W20).
package engine

import (
	"hash/fnv"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
)

// Mode is the process/request engine.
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

// Refresh re-reads CLI2API_ENGINE.
func Refresh() {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("CLI2API_ENGINE")))
	switch Mode(raw) {
	case ModeShadow, ModeV2:
		global.Store(Mode(raw))
	default:
		global.Store(ModeLegacy)
	}
}

// Global returns the process default mode.
func Global() Mode {
	if v := global.Load(); v != nil {
		return v.(Mode)
	}
	return ModeLegacy
}

// ForProvider applies CLI2API_ENGINE_<PROVIDER> override.
func ForProvider(provider string) Mode {
	key := "CLI2API_ENGINE_" + strings.ToUpper(strings.TrimSpace(provider))
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch Mode(raw) {
	case ModeLegacy, ModeShadow, ModeV2:
		return Mode(raw)
	}
	return Global()
}

// Select returns the engine for one request using PCT hashing when in v2 gray.
func Select(provider, requestID string) Mode {
	mode := ForProvider(provider)
	if mode != ModeV2 && mode != ModeShadow {
		return mode
	}
	pct := pctFromEnv()
	if pct >= 100 {
		return mode
	}
	if pct <= 0 {
		return ModeLegacy
	}
	if hashPct(requestID) < pct {
		return mode
	}
	return ModeLegacy
}

func pctFromEnv() int {
	raw := strings.TrimSpace(os.Getenv("CLI2API_ENGINE_PCT"))
	if raw == "" {
		if Global() == ModeV2 || Global() == ModeShadow {
			return 100
		}
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	if n < 0 {
		return 0
	}
	if n > 100 {
		return 100
	}
	return n
}

func hashPct(requestID string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(requestID))
	return int(h.Sum32() % 100)
}
