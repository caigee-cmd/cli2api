// Package adapters hosts per-provider Spec+Hooks shells (D13).
package adapters

import (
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
	"github.com/caigee-cmd/cli2api/internal/core/registry"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

// LoadBuiltins registers every embedded adapter Spec into r.
func LoadBuiltins(r *registry.Registry) error {
	loaders := []func() (providerspec.Spec, error){
		adapterwb.Spec,
		adaptercustom.Spec,
		qoder.Spec,
		trae.Spec,
		kimi.Spec,
		codearts.Spec,
		command.Spec,
		meta.Spec,
		devin.Spec,
		kiro.Spec,
		doubaowork.Spec,
		codex.Spec,
		qwenwork.Spec,
		minimaxcode.Spec,
		deveco.Spec,
		opencode.Spec,
		freemilk.Spec,
		zhipu.Spec,
		openaicompat.Spec,
	}
	for _, load := range loaders {
		s, err := load()
		if err != nil {
			return err
		}
		if err := r.UpsertSpec(s); err != nil {
			return err
		}
	}
	return r.ValidateStartup()
}
