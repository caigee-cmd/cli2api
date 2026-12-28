package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Invent is a forbidden fill: client omitted a field and the gateway would
// invent a value from catalog, console store, or wire defaults.
const ClassInvent = "invent"

// ShadowInvent reports whether CLI2API_SHADOW_INVENT is enabled.
// When on, LogInvent records would-be invent fills without changing behavior.
func ShadowInvent() bool {
	return shadowInvent.Load()
}

// RefreshShadowInvent re-reads the env flag (tests / late bootstrap).
func RefreshShadowInvent() {
	raw := strings.TrimSpace(os.Getenv("CLI2API_SHADOW_INVENT"))
	on := raw == "1" || strings.EqualFold(raw, "true") || strings.EqualFold(raw, "on")
	shadowInvent.Store(on)
}

func init() {
	RefreshShadowInvent()
}

var shadowInvent atomic.Bool

// InventEvent is one shadowed invent attribution.
type InventEvent struct {
	Provider string
	Field    string
	Source   string
	Value    string
}

var (
	inventMu sync.Mutex
	recent   []InventEvent
	capN     = 256
)

// LogInvent records an invent that the live path still applies (P0) or would
// have applied. No-op unless ShadowInvent is on. Always safe to call.
func LogInvent(provider, field, source, value string) {
	if !ShadowInvent() {
		return
	}
	provider = strings.TrimSpace(provider)
	field = strings.TrimSpace(field)
	source = strings.TrimSpace(source)
	if provider == "" {
		provider = "?"
	}
	if field == "" {
		return
	}
	ev := InventEvent{Provider: provider, Field: field, Source: source, Value: value}
	inventMu.Lock()
	recent = append(recent, ev)
	if len(recent) > capN {
		recent = recent[len(recent)-capN:]
	}
	inventMu.Unlock()
	log.Printf("[shadow-invent] class=%s provider=%s field=%s source=%s value=%s",
		ClassInvent, provider, field, source, value)
}

// DiffOutboundBodies compares the live outbound JSON object against a
// ClientParams-only (no invent) reconstruction. Logs each top-level key that
// differs or exists only on one side. No-op unless ShadowInvent is on.
func DiffOutboundBodies(provider string, live, clientOnly []byte) {
	if !ShadowInvent() {
		return
	}
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "?"
	}
	liveMap := map[string]any{}
	onlyMap := map[string]any{}
	if len(live) > 0 {
		_ = json.Unmarshal(live, &liveMap)
	}
	if len(clientOnly) > 0 {
		_ = json.Unmarshal(clientOnly, &onlyMap)
	}
	keys := map[string]struct{}{}
	for k := range liveMap {
		keys[k] = struct{}{}
	}
	for k := range onlyMap {
		keys[k] = struct{}{}
	}
	ordered := make([]string, 0, len(keys))
	for k := range keys {
		ordered = append(ordered, k)
	}
	sort.Strings(ordered)
	for _, key := range ordered {
		lv, lok := liveMap[key]
		ov, ook := onlyMap[key]
		switch {
		case lok && !ook:
			LogInvent(provider, key, "live_only", summarizeValue(lv))
		case !lok && ook:
			LogInvent(provider, key, "client_only", summarizeValue(ov))
		case lok && ook:
			lb, _ := json.Marshal(lv)
			ob, _ := json.Marshal(ov)
			if string(lb) != string(ob) {
				LogInvent(provider, key, "diverged", summarizeValue(lv))
			}
		}
	}
}

func summarizeValue(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s := string(b)
	if len(s) > 120 {
		return s[:117] + "..."
	}
	return s
}

// ForceStreamTrue sets body["stream"]=true. Omitted stream is a silent protocol
// fill; only an explicit non-true client value logs protocol_override.
// Callers that rebuild from ChatRequest (bool collapses omit/false) must force
// silently instead — do not use this helper on that path.
func ForceStreamTrue(provider string, body map[string]any) {
	if v, ok := body["stream"]; ok && !isJSONTrue(v) {
		LogInvent(provider, "stream", "protocol_override", "true")
	}
	body["stream"] = true
}

// ForceStreamTrueRaw is the json.RawMessage-field twin of ForceStreamTrue.
func ForceStreamTrueRaw(provider string, fields map[string]json.RawMessage) {
	if raw, ok := fields["stream"]; ok {
		if string(bytes.TrimSpace(raw)) != "true" {
			LogInvent(provider, "stream", "protocol_override", "true")
		}
	}
	fields["stream"] = json.RawMessage(`true`)
}

func isJSONTrue(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(strings.TrimSpace(t), "true")
	default:
		return false
	}
}

// RecentInvent returns a copy of the invent ring for tests.
func RecentInvent() []InventEvent {
	inventMu.Lock()
	defer inventMu.Unlock()
	out := make([]InventEvent, len(recent))
	copy(out, recent)
	return out
}

// ResetInvent clears the invent ring for tests.
func ResetInvent() {
	inventMu.Lock()
	recent = nil
	inventMu.Unlock()
}
