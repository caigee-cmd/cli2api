package command

import (
	_ "embed"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

//go:embed spec.yaml
var specYAML []byte

func Spec() (providerspec.Spec, error) {
	return providerspec.Parse(specYAML)
}

// TransformIDs stays empty by contract: providers/command builds the /alpha/generate
// envelope from ChatRequest (buildGenerateRequest) with no PrepareBody-style
// []byte surface; Identity declares the typed_builder reason.
func TransformIDs() []string { return nil }

func Hooks() providerspec.Hooks {
	return providerspec.Hooks{Runtime: providerspec.RuntimeInProcess, TransformIDs: TransformIDs(), Identity: Identity()}
}

// Identity declares the explicit identity-PrepareBody contract: outbound
// bodies are rebuilt from the typed ChatRequest by providers/command.buildGenerateRequest, so
// there is no []byte prepare surface for TransformIDs.
func Identity() *providerspec.IdentityContract {
	return &providerspec.IdentityContract{
		Reason:  providerspec.IdentityTypedBuilder,
		Builder: "providers/command.buildGenerateRequest",
	}
}

// PrepareBody is intentionally the identity function (see Identity).
func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	return src, nil, nil
}
