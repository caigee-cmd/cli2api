package conformance_test

import (
	"context"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/adapters/codearts"
	"github.com/caigee-cmd/cli2api/internal/adapters/codex"
	"github.com/caigee-cmd/cli2api/internal/adapters/command"
	adaptercustom "github.com/caigee-cmd/cli2api/internal/adapters/custom"
	"github.com/caigee-cmd/cli2api/internal/adapters/deveco"
	"github.com/caigee-cmd/cli2api/internal/adapters/devin"
	"github.com/caigee-cmd/cli2api/internal/adapters/freemilk"
	"github.com/caigee-cmd/cli2api/internal/adapters/kimi"
	"github.com/caigee-cmd/cli2api/internal/adapters/kiro"
	"github.com/caigee-cmd/cli2api/internal/adapters/meta"
	"github.com/caigee-cmd/cli2api/internal/adapters/minimaxcode"
	"github.com/caigee-cmd/cli2api/internal/adapters/openaicompat"
	"github.com/caigee-cmd/cli2api/internal/adapters/opencode"
	"github.com/caigee-cmd/cli2api/internal/adapters/qoder"
	"github.com/caigee-cmd/cli2api/internal/adapters/qwenwork"
	"github.com/caigee-cmd/cli2api/internal/adapters/trae"
	adapterwb "github.com/caigee-cmd/cli2api/internal/adapters/workbuddy"
	"github.com/caigee-cmd/cli2api/internal/adapters/zhipu"
	"github.com/caigee-cmd/cli2api/internal/conformance"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	pcodearts "github.com/caigee-cmd/cli2api/internal/providers/codearts"
	pcodex "github.com/caigee-cmd/cli2api/internal/providers/codex"
	pcommand "github.com/caigee-cmd/cli2api/internal/providers/command"
	pcustom "github.com/caigee-cmd/cli2api/internal/providers/custom"
	pdeveco "github.com/caigee-cmd/cli2api/internal/providers/deveco"
	pdevin "github.com/caigee-cmd/cli2api/internal/providers/devin"
	pfreemilk "github.com/caigee-cmd/cli2api/internal/providers/freemilk"
	pkimi "github.com/caigee-cmd/cli2api/internal/providers/kimi"
	pkiro "github.com/caigee-cmd/cli2api/internal/providers/kiro"
	pmeta "github.com/caigee-cmd/cli2api/internal/providers/meta"
	pminimax "github.com/caigee-cmd/cli2api/internal/providers/minimaxcode"
	popencode "github.com/caigee-cmd/cli2api/internal/providers/opencode"
	pqoder "github.com/caigee-cmd/cli2api/internal/providers/qoder"
	pqwenwork "github.com/caigee-cmd/cli2api/internal/providers/qwenwork"
	ptrae "github.com/caigee-cmd/cli2api/internal/providers/trae"
	pworkbuddy "github.com/caigee-cmd/cli2api/internal/providers/workbuddy"
	pzhipu "github.com/caigee-cmd/cli2api/internal/providers/zhipu"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

type adapterSurface struct {
	name        string
	spec        func() (providerspec.Spec, error)
	transforms  func() []string
	prepareBody func([]byte) ([]byte, []policy.TraceEntry, error)
	// identity is non-nil only for adapters whose PrepareBody is intentionally
	// the byte identity and whose TransformIDs is empty (see IdentityContract).
	identity func() *providerspec.IdentityContract
	// adapter returns the live runtime Adapter for C1-C5 Spec/Runtime parity.
	// Nil for spec-only shells.
	adapter func() providers.Adapter
}

func TestAllProvidersConformanceFixture(t *testing.T) {
	adapters := []adapterSurface{
		{"workbuddy", adapterwb.Spec, adapterwb.TransformIDs, adapterwb.PrepareBody, nil, func() providers.Adapter { return pworkbuddy.NewClient(nil).Adapter() }},
		{"custom", adaptercustom.Spec, adaptercustom.TransformIDs, adaptercustom.PrepareBody, adaptercustom.Identity, func() providers.Adapter { return pcustom.NewClient(nil).Adapter() }},
		{"qoder", qoder.Spec, qoder.TransformIDs, qoder.PrepareBody, qoder.Identity, func() providers.Adapter { return pqoder.NewClient().Adapter() }},
		{"trae", trae.Spec, trae.TransformIDs, trae.PrepareBody, nil, func() providers.Adapter { return ptrae.NewClient(nil).Adapter() }},
		{"kimi", kimi.Spec, kimi.TransformIDs, kimi.PrepareBody, nil, func() providers.Adapter { return pkimi.NewClient(nil).Adapter() }},
		{"codearts", codearts.Spec, codearts.TransformIDs, codearts.PrepareBody, codearts.Identity, func() providers.Adapter { return pcodearts.NewClient(nil).Adapter() }},
		{"command", command.Spec, command.TransformIDs, command.PrepareBody, command.Identity, func() providers.Adapter { return pcommand.NewClient(nil).Adapter() }},
		{"meta", meta.Spec, meta.TransformIDs, meta.PrepareBody, meta.Identity, func() providers.Adapter { return pmeta.NewClient(nil).Adapter() }},
		{"devin", devin.Spec, devin.TransformIDs, devin.PrepareBody, devin.Identity, func() providers.Adapter { return pdevin.NewClient(nil).Adapter() }},
		{"kiro", kiro.Spec, kiro.TransformIDs, kiro.PrepareBody, kiro.Identity, func() providers.Adapter { return pkiro.NewClient(nil).Adapter() }},
		{"codex", codex.Spec, codex.TransformIDs, codex.PrepareBody, codex.Identity, func() providers.Adapter { return pcodex.NewClient(nil).Adapter() }},
		{"qwenwork", qwenwork.Spec, qwenwork.TransformIDs, qwenwork.PrepareBody, qwenwork.Identity, func() providers.Adapter { return pqwenwork.NewClient(nil).Adapter() }},
		{"minimaxcode", minimaxcode.Spec, minimaxcode.TransformIDs, minimaxcode.PrepareBody, minimaxcode.Identity, func() providers.Adapter { return pminimax.NewClient(nil).Adapter() }},
		{"deveco", deveco.Spec, deveco.TransformIDs, deveco.PrepareBody, deveco.Identity, func() providers.Adapter { return pdeveco.NewClient(nil).Adapter() }},
		{"opencode", opencode.Spec, opencode.TransformIDs, opencode.PrepareBody, nil, func() providers.Adapter { return popencode.NewClient(nil).Adapter() }},
		{"freemilk", freemilk.Spec, freemilk.TransformIDs, freemilk.PrepareBody, nil, func() providers.Adapter { return pfreemilk.NewClient(nil).Adapter() }},
		{"zhipu", zhipu.Spec, zhipu.TransformIDs, zhipu.PrepareBody, nil, func() providers.Adapter { return pzhipu.NewClient(nil).Adapter() }},
		{"openaicompat", openaicompat.Spec, openaicompat.TransformIDs, openaicompat.PrepareBody, nil, nil},
	}
	if len(adapters) != 18 {
		t.Fatalf("adapter count=%d want 18 (+ catalog completeness checked via specs)", len(adapters))
	}
	reg := providerspec.NewRegistry()
	for _, a := range adapters {
		t.Run(a.name, func(t *testing.T) {
			spec, err := a.spec()
			if err != nil {
				t.Fatal(err)
			}
			if err := reg.Register(spec); err != nil {
				t.Fatal(err)
			}
			// Identity contract: declared identity adapters must really be
			// identity; undeclared adapters must expose transforms.
			var identity *providerspec.IdentityContract
			if a.identity != nil {
				identity = a.identity()
			}
			if err := conformance.CheckIdentityContract(conformance.IdentityInput{
				Name:         a.name,
				Spec:         spec,
				TransformIDs: a.transforms(),
				PrepareBody:  a.prepareBody,
				Identity:     identity,
			}); err != nil {
				t.Error(err)
			}
			var adapterPtr *providers.Adapter
			if a.adapter != nil {
				adapter := a.adapter()
				adapterPtr = &adapter
			}
			var descriptorPtr *providers.ProviderDescriptor
			if descriptor, ok := providers.Get(a.name); ok {
				descriptorPtr = &descriptor
			}
			res := conformance.Run(context.Background(), conformance.Harness{
				Spec:         spec,
				TransformIDs: a.transforms(),
				PrepareBody:  a.prepareBody,
				Live:         false,
				Adapter:      adapterPtr,
				Descriptor:   descriptorPtr,
			})
			if !res.OK {
				for _, c := range res.Cases {
					if !c.OK {
						t.Errorf("%s %s: %s", c.ID, c.Name, c.Message)
					}
				}
			}
		})
	}
	if len(reg.List()) != 18 {
		t.Fatalf("registry size=%d", len(reg.List()))
	}
}
