package adapters_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/adapters"
	"github.com/caigee-cmd/cli2api/internal/core/registry"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

// specOnlyIDs are embedded Spec shells without a RegisterProviders Adapter
// (template / shared OpenAI-compat base).
var specOnlyIDs = map[string]struct{}{
	"openaicompat": {},
}

func TestProtocolCapabilityMatrixFromSpecs(t *testing.T) {
	r := registry.New()
	if err := adapters.LoadBuiltins(r); err != nil {
		t.Fatal(err)
	}
	snap := r.Snapshot()
	if len(snap.Specs) == 0 {
		t.Fatal("no specs loaded")
	}

	productionRuntimeIDs := map[string]struct{}{}
	for _, id := range adapters.ProductionProviderIDs() {
		productionRuntimeIDs[id] = struct{}{}
	}

	seen := map[string]providerspec.Spec{}
	for _, s := range snap.Specs {
		seen[s.ID] = s
		assertSpecProtocolSurface(t, s)
		assertDialectNativeRules(t, s)
	}

	for id := range productionRuntimeIDs {
		if _, ok := seen[id]; !ok {
			t.Errorf("production runtime %q missing from LoadBuiltins Specs", id)
		}
	}
	for id := range specOnlyIDs {
		if _, ok := seen[id]; !ok {
			t.Errorf("spec-only %q missing from LoadBuiltins", id)
		}
		if _, ok := productionRuntimeIDs[id]; ok {
			t.Errorf("spec-only %q must not also be listed as production runtime", id)
		}
	}
	wantCount := len(productionRuntimeIDs) + len(specOnlyIDs)
	if len(seen) != wantCount {
		t.Errorf("spec count=%d want %d (runtime+spec-only)", len(seen), wantCount)
	}
}

func TestProductionProviderIDsUniqueAndNonEmpty(t *testing.T) {
	ids := adapters.ProductionProviderIDs()
	if len(ids) == 0 {
		t.Fatal("ProductionProviderIDs empty")
	}
	seen := map[string]struct{}{}
	for _, id := range ids {
		if id == "" {
			t.Fatal("empty provider id")
		}
		if _, ok := seen[id]; ok {
			t.Fatalf("duplicate provider id %q", id)
		}
		seen[id] = struct{}{}
	}
}

func assertSpecProtocolSurface(t *testing.T, s providerspec.Spec) {
	t.Helper()
	switch s.Dialect {
	case providerspec.DialectOpenAIChat, providerspec.DialectAnthropic,
		providerspec.DialectResponses, providerspec.DialectCOSY,
		providerspec.DialectSolo, providerspec.DialectPrivate, providerspec.DialectAuto:
	default:
		t.Errorf("%s: unknown dialect %q", s.ID, s.Dialect)
	}
	for _, entry := range s.NativeEntries {
		switch entry {
		case "chat", "messages", "responses":
		default:
			t.Errorf("%s: unknown native entry %q", s.ID, entry)
		}
	}
	if s.ID == "" || s.Label == "" {
		t.Errorf("spec missing id/label: %+v", s)
	}
}

// assertDialectNativeRules encodes the dialect/native capability contract at
// Spec level. Passthrough-capable public dialects must advertise their entry;
// proprietary dialects (COSY/Solo/private) and multi-protocol auto endpoints
// may advertise none or the entries their raw path actually supports. The
// runtime adapter parity test verifies the exact Native* slots.
func assertDialectNativeRules(t *testing.T, s providerspec.Spec) {
	t.Helper()
	switch s.Dialect {
	case providerspec.DialectOpenAIChat:
		if !hasNativeEntry(s, "chat") {
			t.Errorf("%s: openai_chat dialect should declare native_entries chat", s.ID)
		}
	case providerspec.DialectAnthropic:
		if !hasNativeEntry(s, "messages") {
			t.Errorf("%s: anthropic dialect should declare native_entries messages", s.ID)
		}
	case providerspec.DialectResponses:
		if !hasNativeEntry(s, "responses") {
			t.Errorf("%s: responses dialect should declare native_entries responses", s.ID)
		}
	case providerspec.DialectCOSY, providerspec.DialectSolo, providerspec.DialectPrivate, providerspec.DialectAuto:
		// Proprietary / auto: Spec may list chat/messages/responses only when
		// the runtime adapter exposes the matching Native* slot.
	}
}

func hasNativeEntry(s providerspec.Spec, entry string) bool {
	for _, e := range s.NativeEntries {
		if e == entry {
			return true
		}
	}
	return false
}
