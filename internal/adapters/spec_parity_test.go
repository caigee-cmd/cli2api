package adapters

import (
	"reflect"
	"sort"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/adapters/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/core/registry"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/codearts"
	"github.com/caigee-cmd/cli2api/internal/providers/codex"
	"github.com/caigee-cmd/cli2api/internal/providers/command"
	"github.com/caigee-cmd/cli2api/internal/providers/custom"
	"github.com/caigee-cmd/cli2api/internal/providers/deveco"
	"github.com/caigee-cmd/cli2api/internal/providers/devin"
	"github.com/caigee-cmd/cli2api/internal/providers/freemilk"
	"github.com/caigee-cmd/cli2api/internal/providers/kimi"
	"github.com/caigee-cmd/cli2api/internal/providers/kiro"
	"github.com/caigee-cmd/cli2api/internal/providers/meta"
	"github.com/caigee-cmd/cli2api/internal/providers/minimaxcode"
	"github.com/caigee-cmd/cli2api/internal/providers/opencode"
	"github.com/caigee-cmd/cli2api/internal/providers/qoder"
	"github.com/caigee-cmd/cli2api/internal/providers/qwenwork"
	"github.com/caigee-cmd/cli2api/internal/providers/trae"
	"github.com/caigee-cmd/cli2api/internal/providers/workbuddy"
	"github.com/caigee-cmd/cli2api/internal/providers/zhipu"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

// TestBuiltinSpecRuntimeParity is the conformance guard between the embedded
// declarative Specs, the provider descriptor registry (console/import facts),
// and the live Runtime Adapter capability slots. Spec drift used to hide
// mismatches such as Codex advertising chat instead of responses or MiniMax
// advertising OpenAI chat while speaking Anthropic Messages.
func TestBuiltinSpecRuntimeParity(t *testing.T) {
	r := registry.New()
	if err := LoadBuiltins(r); err != nil {
		t.Fatal(err)
	}
	snap := r.Snapshot()

	adapters := []providers.Adapter{
		workbuddy.NewClient(nil).Adapter(),
		trae.NewClient(nil).Adapter(),
		devin.NewClient(nil).Adapter(),
		command.NewClient(nil).Adapter(),
		codex.NewClient(nil).Adapter(),
		zhipu.NewClient(nil).Adapter(),
		qwenwork.NewClient(nil).Adapter(),
		kimi.NewClient(nil).Adapter(),
		minimaxcode.NewClient(nil).Adapter(),
		codearts.NewClient(nil).Adapter(),
		kiro.NewClient(nil).Adapter(),
		meta.NewClient(nil).Adapter(),
		opencode.NewClient(nil).Adapter(),
		custom.NewClient(nil).Adapter(),
		freemilk.NewClient(nil).Adapter(),
		deveco.NewClient(nil).Adapter(),
		qoder.NewClient().Adapter(),
	}
	byID := make(map[string]providers.Adapter, len(adapters))
	for _, adapter := range adapters {
		if _, dup := byID[adapter.ID]; dup {
			t.Fatalf("duplicate runtime adapter id %q", adapter.ID)
		}
		byID[adapter.ID] = adapter
	}

	production := ProductionProviderIDs()
	if len(production) != len(byID) {
		t.Fatalf("production ids=%d runtime adapters=%d", len(production), len(byID))
	}
	for _, id := range production {
		spec, ok := snap.Specs[id]
		if !ok {
			t.Fatalf("%s: missing embedded Spec", id)
		}
		adapter, ok := byID[id]
		if !ok {
			t.Fatalf("%s: missing runtime Adapter", id)
		}
		descriptor, ok := providers.Get(id)
		if !ok {
			t.Fatalf("%s: missing provider descriptor", id)
		}
		t.Run(id, func(t *testing.T) {
			checkSpecDescriptor(t, spec, descriptor)
			checkSpecCapabilityMatrix(t, spec, descriptor, adapter)
			checkSpecAdapter(t, spec, adapter)
		})
	}

	if _, ok := snap.Specs["openaicompat"]; !ok {
		t.Fatal("spec-only openaicompat missing")
	}
	if spec, err := openaicompat.Spec(); err != nil || spec.ID != "openaicompat" {
		t.Fatalf("openaicompat Spec: %+v err=%v", spec, err)
	}
}

func checkSpecDescriptor(t *testing.T, spec providerspec.Spec, d providers.ProviderDescriptor) {
	t.Helper()
	if spec.Label != d.Label {
		t.Errorf("label spec=%q descriptor=%q", spec.Label, d.Label)
	}
	// Qoder has an in-process PAT adapter while legacy accounts still run in a
	// child process; the Spec describes the in-process shell.
	if d.ID != "qoder" && string(spec.Runtime) != string(d.Runtime) {
		t.Errorf("runtime spec=%q descriptor=%q", spec.Runtime, d.Runtime)
	}
	if got, want := sortedAuthTypes(spec.EffectiveAuthTypes()), sortedProviderAuthTypes(d.AuthTypes); !reflect.DeepEqual(got, want) {
		t.Errorf("auth_types spec=%v descriptor=%v", got, want)
	}
	if got, want := sortedStrings(spec.CredentialFormats), sortedStrings(d.CredentialFormats); !reflect.DeepEqual(got, want) {
		t.Errorf("credential_formats spec=%v descriptor=%v", got, want)
	}
	if spec.Capabilities != toSpecCapabilities(d.Capabilities) {
		t.Errorf("capabilities spec=%+v descriptor=%+v", spec.Capabilities, d.Capabilities)
	}
	if spec.DefaultRegion != d.DefaultRegion {
		t.Errorf("default_region spec=%q descriptor=%q", spec.DefaultRegion, d.DefaultRegion)
	}
	if len(spec.Regions) != len(d.Regions) {
		t.Errorf("regions spec=%d descriptor=%d", len(spec.Regions), len(d.Regions))
	}
	byID := make(map[string]providers.RegionDescriptor, len(d.Regions))
	for _, region := range d.Regions {
		byID[region.ID] = region
	}
	for _, region := range spec.Regions {
		want, ok := byID[region.ID]
		if !ok {
			t.Errorf("spec region %q not in descriptor", region.ID)
			continue
		}
		if region.Label != want.Label || region.ChatBase != want.ChatBase ||
			region.BillingBase != want.BillingBase || region.AuthBase != want.AuthBase ||
			region.DefaultDomain != want.DefaultDomain {
			t.Errorf("region %s spec=%+v descriptor=%+v", region.ID, region, want)
		}
		delete(byID, region.ID)
	}
	for id := range byID {
		t.Errorf("descriptor region %q missing from spec", id)
	}
}

func checkSpecCapabilityMatrix(t *testing.T, spec providerspec.Spec, d providers.ProviderDescriptor, adapter providers.Adapter) {
	t.Helper()
	want := d.CapabilityMatrix()
	got := adapter.CapabilityMatrix()
	if !got.Equal(want) {
		t.Errorf("capability matrix adapter=%+v descriptor=%+v", got, want)
	}
	if spec.Capabilities.Embeddings != want.Embeddings || spec.Capabilities.Gemini != want.Gemini || spec.Capabilities.Audio != want.Audio || spec.Capabilities.Video != want.Video {
		t.Errorf("spec protocol/media capabilities=%+v matrix=%+v", spec.Capabilities, want)
	}
	if want.Embeddings || want.Gemini || want.Audio || want.Video {
		t.Errorf("production provider claims unimplemented capability: %+v", want)
	}
}
func checkSpecAdapter(t *testing.T, spec providerspec.Spec, adapter providers.Adapter) {
	t.Helper()
	wantDialect := runtimeDialectToSpec(adapter.Dialect())
	if spec.ID == "custom" {
		// Custom is a multi-protocol endpoint: its Spec dialect is auto even
		// though the default adapter wire is OpenAI chat.
		if spec.Dialect != providerspec.DialectAuto {
			t.Errorf("custom dialect=%q want auto", spec.Dialect)
		}
	} else if spec.Dialect != wantDialect {
		t.Errorf("dialect spec=%q runtime=%q", spec.Dialect, wantDialect)
	}
	var runtimeEntries []string
	if adapter.AllowsNativeEntry(providers.NativeEntryChat) {
		runtimeEntries = append(runtimeEntries, "chat")
	}
	if adapter.AllowsNativeEntry(providers.NativeEntryMessages) {
		runtimeEntries = append(runtimeEntries, "messages")
	}
	if adapter.AllowsNativeEntry(providers.NativeEntryResponses) {
		runtimeEntries = append(runtimeEntries, "responses")
	}
	if got, want := sortedStrings(spec.NativeEntries), sortedStrings(runtimeEntries); !reflect.DeepEqual(got, want) {
		t.Errorf("native_entries spec=%v runtime=%v", got, want)
	}
}

func runtimeDialectToSpec(d providers.UpstreamDialect) providerspec.Dialect {
	switch d {
	case providers.DialectOpenAIChat:
		return providerspec.DialectOpenAIChat
	case providers.DialectAnthropicMessages:
		return providerspec.DialectAnthropic
	case providers.DialectOpenAIResponses:
		return providerspec.DialectResponses
	case providers.DialectCOSY:
		return providerspec.DialectCOSY
	case providers.DialectSolo:
		return providerspec.DialectSolo
	default:
		return providerspec.DialectPrivate
	}
}

func toSpecCapabilities(c providers.ProviderCapabilities) providerspec.Capabilities {
	return providerspec.Capabilities{
		Chat: c.Chat, Stream: c.Stream, Tools: c.Tools, Images: c.Images,
		Reasoning: c.Reasoning, ModelCatalog: c.ModelCatalog, Usage: c.Usage,
		Login: c.Login, BrowserLogin: c.BrowserLogin, PATLogin: c.PATLogin,
		ImportExport: c.ImportExport,
	}
}

func sortedAuthTypes(values []providerspec.AuthType) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = string(value)
	}
	sort.Strings(out)
	return out
}

func sortedProviderAuthTypes(values []providers.AuthType) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = string(value)
	}
	sort.Strings(out)
	return out
}

func sortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
