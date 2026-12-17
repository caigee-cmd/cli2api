package doubaowork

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

func TransformIDs() []string { return nil }

func Hooks() providerspec.Hooks {
	return providerspec.Hooks{Runtime: providerspec.RuntimeInProcess, TransformIDs: TransformIDs(), Identity: Identity()}
}

// Identity declares the explicit identity-PrepareBody contract: outbound
// bodies are rebuilt from the typed ChatRequest by providers/doubaowork.buildUpstreamBody, so
// there is no []byte prepare surface for TransformIDs.
func Identity() *providerspec.IdentityContract {
	return &providerspec.IdentityContract{
		Reason:  providerspec.IdentityTypedBuilder,
		Builder: "providers/doubaowork.buildUpstreamBody",
	}
}

func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	return src, nil, nil
}
