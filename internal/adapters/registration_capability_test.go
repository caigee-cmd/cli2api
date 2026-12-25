package adapters

import (
	"testing"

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
)

func capabilityTestAdapters() []providers.Adapter {
	return []providers.Adapter{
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
}

func TestRegisteredAdapterCapabilityMatrixMatchesInterfaces(t *testing.T) {
	registry := providers.NewCapabilityRegistry()
	adapters := capabilityTestAdapters()
	byID := make(map[string]providers.Adapter, len(adapters))
	for _, adapter := range adapters {
		if _, duplicate := byID[adapter.ID]; duplicate {
			t.Fatalf("duplicate adapter id %q", adapter.ID)
		}
		byID[adapter.ID] = adapter
	}

	for _, id := range ProductionProviderIDs() {
		adapter, ok := byID[id]
		if !ok {
			t.Fatalf("%s: missing runtime adapter", id)
		}
		descriptor, ok := providers.Get(id)
		if !ok {
			t.Fatalf("%s: missing provider descriptor", id)
		}
		matrix := adapter.CapabilityMatrix()
		if want := descriptor.CapabilityMatrix(); !matrix.Equal(want) {
			t.Errorf("%s: adapter matrix=%+v descriptor matrix=%+v", id, matrix, want)
		}
		if err := providers.ValidateAdapterCapabilities(adapter); err != nil {
			t.Errorf("%s: capability validation failed: %v", id, err)
		}
		if err := registry.RegisterAdapter(adapter); err != nil {
			t.Errorf("%s: RegisterAdapter failed: %v", id, err)
		}
		got, ok := registry.Matrix(id)
		if !ok || !got.Equal(matrix) {
			t.Errorf("%s: capability registry matrix=%+v ok=%v want=%+v", id, got, ok, matrix)
		}

		if got := adapter.Embeddings != nil; got != matrix.Embeddings {
			t.Errorf("%s: Embeddings slot=%v matrix=%v", id, got, matrix.Embeddings)
		}
		if got := adapter.Gemini != nil; got != matrix.Gemini {
			t.Errorf("%s: Gemini slot=%v matrix=%v", id, got, matrix.Gemini)
		}
		if got := adapter.Chat != nil || adapter.NativeChat != nil || adapter.NativeChatNonStream != nil; got != matrix.Chat {
			t.Errorf("%s: Chat slots=%v matrix=%v", id, got, matrix.Chat)
		}
		if got := (adapter.NativeAnthropic != nil || adapter.NativeAnthropicNonStream != nil) &&
			adapter.AllowsNativeEntry(providers.NativeEntryMessages); got != matrix.Messages {
			t.Errorf("%s: Messages slots=%v matrix=%v", id, got, matrix.Messages)
		}
		if got := adapter.NativeResponses != nil && adapter.AllowsNativeEntry(providers.NativeEntryResponses); got != matrix.Responses {
			t.Errorf("%s: Responses slots=%v matrix=%v", id, got, matrix.Responses)
		}
		if got := adapter.Models != nil; got != matrix.Models {
			t.Errorf("%s: Models slot=%v matrix=%v", id, got, matrix.Models)
		}

		for _, capability := range []string{
			providers.CapabilityChat, providers.CapabilityMessages, providers.CapabilityResponses,
			providers.CapabilityEmbeddings, providers.CapabilityGemini, providers.CapabilityAudio,
			providers.CapabilityVideo, providers.CapabilityStream, providers.CapabilityModels,
			providers.CapabilityTools, providers.CapabilityReasoning, providers.CapabilityMultimodal,
			providers.CapabilityUsage,
		} {
			if adapter.Supports(capability) != matrix.Supports(capability) {
				t.Errorf("%s: Supports(%q)=%v matrix=%v", id, capability, adapter.Supports(capability), matrix.Supports(capability))
			}
		}
	}

	runtimeRegistry := providers.NewRegistry()
	for _, adapter := range adapters {
		runtimeRegistry.Register(adapter)
	}
	if err := runtimeRegistry.ValidateCapabilities(); err != nil {
		t.Fatalf("runtime registry capability validation failed: %v", err)
	}
	for _, id := range ProductionProviderIDs() {
		matrix, ok := runtimeRegistry.CapabilityMatrix(id)
		if !ok {
			t.Fatalf("%s: runtime registry missing matrix", id)
		}
		if !matrix.Equal(byID[id].CapabilityMatrix()) {
			t.Errorf("%s: runtime registry matrix=%+v want=%+v", id, matrix, byID[id].CapabilityMatrix())
		}
		if runtimeRegistry.Supports(id, "embeddings") != matrix.Embeddings {
			t.Errorf("%s: runtime registry Supports(embeddings) diverged", id)
		}
	}
}
