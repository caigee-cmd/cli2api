package adapters

import (
	"context"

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

// QoderWire carries process-level bindings that only app/runtime can supply.
type QoderWire struct {
	Locate   func(string) (string, bool)
	ProxyKey func() string
	RegionOf func(ctx context.Context, accountID string) (string, error)
	PATStore qoder.PATStore
	Direct   *qoder.Direct
}

// RuntimeProviders is the adapters-owned registration result. Callers (app)
// must not construct concrete provider clients themselves.
type RuntimeProviders struct {
	Registry  *providers.Registry
	WorkBuddy *workbuddy.Client
}

// ProductionProviderIDs is the ordered set RegisterProviders exposes at
// runtime. Spec-only shells (e.g. openaicompat) are intentionally absent.
// Tests and docs must derive production membership from this list rather than
// a parallel hand-maintained table.
func ProductionProviderIDs() []string {
	return []string{
		"workbuddy", "trae", "devin", "command", "codex", "zhipu", "qwenwork",
		"kimi", "minimaxcode", "codearts", "kiro", "meta", "opencode", "custom",
		"freemilk", "deveco", "qoder",
	}
}

// RegisterProviders constructs every in-process provider Adapter through this
// package. store must satisfy each provider's Store surface (typically
// *sqlstore.Store). Business login/quota/chat IO stays in providers/*; assembly
// and Adapter registration are adapters-only (W22 checklist item 4).
func RegisterProviders(store any, qoderWire QoderWire) RuntimeProviders {
	reg := providers.NewRegistry()
	wb := workbuddy.NewClient(store.(workbuddy.Store))
	reg.Register(wb.Adapter())
	reg.Register(trae.NewClient(store.(trae.Store)).Adapter())
	reg.Register(devin.NewClient(store.(devin.Store)).Adapter())
	reg.Register(command.NewClient(store.(command.Store)).Adapter())
	reg.Register(codex.NewClient(store.(codex.Store)).Adapter())
	reg.Register(zhipu.NewClient(store.(zhipu.Store)).Adapter())
	reg.Register(qwenwork.NewClient(store.(qwenwork.Store)).Adapter())
	reg.Register(kimi.NewClient(store.(kimi.Store)).Adapter())
	reg.Register(minimaxcode.NewClient(store.(minimaxcode.Store)).Adapter())
	reg.Register(codearts.NewClient(store.(codearts.Store)).Adapter())
	reg.Register(kiro.NewClient(store.(kiro.Store)).Adapter())
	reg.Register(meta.NewClient(store.(meta.Store)).Adapter())
	reg.Register(opencode.NewClient(store.(opencode.Store)).Adapter())
	reg.Register(custom.NewClient(store.(custom.Store)).Adapter())
	reg.Register(freemilk.NewClient(store.(freemilk.Store)).Adapter())
	reg.Register(deveco.NewClient(store.(deveco.Store)).Adapter())

	qc := qoder.NewClient()
	if qoderWire.Locate != nil || qoderWire.ProxyKey != nil {
		qc.Bind(qoderWire.Locate, qoderWire.ProxyKey)
	}
	if qoderWire.Direct != nil {
		qc.SetDirect(qoderWire.Direct)
	}
	if qoderWire.PATStore != nil {
		qc.SetPATStore(qoderWire.PATStore, qoderWire.RegionOf)
	}
	reg.Register(qc.Adapter())

	want := ProductionProviderIDs()
	got := map[string]struct{}{}
	for _, id := range reg.IDs() {
		got[id] = struct{}{}
	}
	if len(got) != len(want) {
		panic("adapters.RegisterProviders: registry size mismatch vs ProductionProviderIDs")
	}
	for _, id := range want {
		if _, ok := got[id]; !ok {
			panic("adapters.RegisterProviders: missing provider " + id)
		}
	}
	if err := reg.ValidateCapabilities(); err != nil {
		panic("adapters.RegisterProviders: " + err.Error())
	}

	return RuntimeProviders{Registry: reg, WorkBuddy: wb}
}

// NewQoderDirect is the adapters-facing constructor so app does not import
// providers/qoder for Direct wiring.
func NewQoderDirect(store qoder.CredentialStore, regionOf func(ctx context.Context, accountID string) (string, error)) *qoder.Direct {
	return qoder.NewDirect(store, regionOf)
}
