package conformance

import (
	"bytes"
	"fmt"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

// IdentityInput is the outbound []byte surface of one adapters/<id> shell plus
// its explicit identity declaration (nil for transforming adapters).
type IdentityInput struct {
	Name         string
	Spec         providerspec.Spec
	TransformIDs []string
	PrepareBody  func([]byte) ([]byte, []policy.TraceEntry, error)
	Identity     *providerspec.IdentityContract
}

// identityFixtures cover valid JSON, stream=false bodies, null/empty fields,
// invalid JSON and empty input. An identity PrepareBody must return every one
// of them byte-for-byte with no trace.
var identityFixtures = [][]byte{
	nil,
	{},
	[]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
	[]byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}],"tools":null,"tool_choice":{"type":"function","function":{"name":""}}}`),
	[]byte(`not-json{`),
}

// CheckIdentityContract enforces the explicit identity-adapter contract in
// both directions:
//
//   - An adapter that declares IdentityContract must have empty TransformIDs,
//     a byte-exact identity PrepareBody (including no trace entries), a known
//     reason, and a reason consistent with the Spec.
//   - An adapter that does not declare IdentityContract must expose at least
//     one TransformID; dropping the transform list without declaring why it is
//     empty fails the build instead of silently disabling transforms.
func CheckIdentityContract(in IdentityInput) error {
	if in.Identity == nil {
		if len(in.TransformIDs) == 0 {
			return fmt.Errorf("%s: TransformIDs is empty without an explicit IdentityContract", in.Name)
		}
		return nil
	}
	switch in.Identity.Reason {
	case providerspec.IdentityProfileNone:
		if in.Spec.TransformProfile != providerspec.ProfileNone {
			return fmt.Errorf("%s: identity reason profile_none requires spec.transform_profile=none, got %q", in.Name, in.Spec.TransformProfile)
		}
	case providerspec.IdentityTypedBuilder:
		if in.Identity.Builder == "" {
			return fmt.Errorf("%s: identity reason typed_builder requires IdentityContract.Builder", in.Name)
		}
		if in.Spec.TransformProfile == providerspec.ProfileNone {
			return fmt.Errorf("%s: typed_builder identity conflicts with spec.transform_profile=none", in.Name)
		}
	default:
		return fmt.Errorf("%s: unknown identity reason %q", in.Name, in.Identity.Reason)
	}
	if len(in.TransformIDs) != 0 {
		return fmt.Errorf("%s: IdentityContract declared but TransformIDs has %d entries", in.Name, len(in.TransformIDs))
	}
	if in.PrepareBody == nil {
		return fmt.Errorf("%s: IdentityContract declared but PrepareBody is nil", in.Name)
	}
	for _, src := range identityFixtures {
		out, trace, err := in.PrepareBody(src)
		if err != nil {
			return fmt.Errorf("%s: identity PrepareBody returned error for %q: %w", in.Name, src, err)
		}
		if !bytes.Equal(out, src) {
			return fmt.Errorf("%s: identity PrepareBody mutated input %q -> %q", in.Name, src, out)
		}
		if len(trace) != 0 {
			return fmt.Errorf("%s: identity PrepareBody emitted %d trace entries", in.Name, len(trace))
		}
	}
	return nil
}
