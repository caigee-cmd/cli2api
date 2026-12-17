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
	"github.com/caigee-cmd/cli2api/internal/adapters/doubaowork"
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
}

func TestAllTwentyProvidersConformanceFixture(t *testing.T) {
	adapters := []adapterSurface{
		{"workbuddy", adapterwb.Spec, adapterwb.TransformIDs, adapterwb.PrepareBody, nil},
		{"custom", adaptercustom.Spec, adaptercustom.TransformIDs, adaptercustom.PrepareBody, adaptercustom.Identity},
		{"qoder", qoder.Spec, qoder.TransformIDs, qoder.PrepareBody, qoder.Identity},
		{"trae", trae.Spec, trae.TransformIDs, trae.PrepareBody, nil},
		{"kimi", kimi.Spec, kimi.TransformIDs, kimi.PrepareBody, nil},
		{"codearts", codearts.Spec, codearts.TransformIDs, codearts.PrepareBody, codearts.Identity},
		{"command", command.Spec, command.TransformIDs, command.PrepareBody, command.Identity},
		{"meta", meta.Spec, meta.TransformIDs, meta.PrepareBody, meta.Identity},
		{"devin", devin.Spec, devin.TransformIDs, devin.PrepareBody, devin.Identity},
		{"kiro", kiro.Spec, kiro.TransformIDs, kiro.PrepareBody, kiro.Identity},
		{"doubaowork", doubaowork.Spec, doubaowork.TransformIDs, doubaowork.PrepareBody, doubaowork.Identity},
		{"codex", codex.Spec, codex.TransformIDs, codex.PrepareBody, codex.Identity},
		{"qwenwork", qwenwork.Spec, qwenwork.TransformIDs, qwenwork.PrepareBody, qwenwork.Identity},
		{"minimaxcode", minimaxcode.Spec, minimaxcode.TransformIDs, minimaxcode.PrepareBody, minimaxcode.Identity},
		{"deveco", deveco.Spec, deveco.TransformIDs, deveco.PrepareBody, deveco.Identity},
		{"opencode", opencode.Spec, opencode.TransformIDs, opencode.PrepareBody, nil},
		{"freemilk", freemilk.Spec, freemilk.TransformIDs, freemilk.PrepareBody, nil},
		{"zhipu", zhipu.Spec, zhipu.TransformIDs, zhipu.PrepareBody, nil},
		{"openaicompat", openaicompat.Spec, openaicompat.TransformIDs, openaicompat.PrepareBody, nil},
	}
	if len(adapters) != 19 {
		t.Fatalf("adapter count=%d want 19 (+ catalog completeness checked via specs)", len(adapters))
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
			res := conformance.Run(context.Background(), conformance.Harness{
				Spec:         spec,
				TransformIDs: a.transforms(),
				PrepareBody:  a.prepareBody,
				Live:         false,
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
	if len(reg.List()) != 19 {
		t.Fatalf("registry size=%d", len(reg.List()))
	}
}
