// Package custom is the v2 adapter shell for Custom API (Gate0 / D13).
// The Spec runtime path is shared with built-ins; business logic stays in
// internal/providers/custom until W12–13 completes the credential upgrade.
package custom

import (
	_ "embed"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

//go:embed spec.yaml
var specYAML []byte

// Spec returns the embedded Provider Spec.
func Spec() (providerspec.Spec, error) {
	return providerspec.Parse(specYAML)
}

// TransformIDs for custom with transform_profile=none: no invent transforms.
func TransformIDs() []string {
	return nil
}

// Hooks returns D13 hooks for custom.
func Hooks() providerspec.Hooks {
	return providerspec.Hooks{
		Runtime:      providerspec.RuntimeInProcess,
		TransformIDs: TransformIDs(),
		Identity:     Identity(),
	}
}

// Identity declares the explicit identity-PrepareBody contract:
// transform_profile=none means ClientParams only, with no wire transforms.
func Identity() *providerspec.IdentityContract {
	return &providerspec.IdentityContract{Reason: providerspec.IdentityProfileNone}
}

// PrepareBody is intentionally the identity function (see Identity).
func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	if len(src) == 0 {
		return src, nil, nil
	}
	return src, nil, nil
}

// CredentialFormats documents dual-read for Gate0 / W12.
const (
	CredentialFormatLegacy = "custom-api-v1"
	CredentialFormatSpec   = "provider-spec-v1"
)
