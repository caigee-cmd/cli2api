package conformance_test

import (
	"bytes"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/conformance"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

func identityBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	return src, nil, nil
}

func identityInput() conformance.IdentityInput {
	return conformance.IdentityInput{
		Name: "probe",
		Spec: providerspec.Spec{TransformProfile: providerspec.ProfileCompat},
		Identity: &providerspec.IdentityContract{
			Reason:  providerspec.IdentityTypedBuilder,
			Builder: "providers/probe.buildBody",
		},
		PrepareBody: identityBody,
	}
}

func TestCheckIdentityContractAcceptsDeclaredIdentity(t *testing.T) {
	in := identityInput()
	if err := conformance.CheckIdentityContract(in); err != nil {
		t.Fatalf("declared identity adapter rejected: %v", err)
	}
	none := in
	none.Spec.TransformProfile = providerspec.ProfileNone
	none.Identity = &providerspec.IdentityContract{Reason: providerspec.IdentityProfileNone}
	if err := conformance.CheckIdentityContract(none); err != nil {
		t.Fatalf("profile_none identity adapter rejected: %v", err)
	}
}

func TestCheckIdentityContractRejectsUndeclaredEmptyTransforms(t *testing.T) {
	in := identityInput()
	in.Identity = nil
	in.TransformIDs = nil
	if err := conformance.CheckIdentityContract(in); err == nil {
		t.Fatal("adapter with empty TransformIDs and no IdentityContract was accepted")
	}
}

func TestCheckIdentityContractRejectsDeclaredTransformDrift(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*conformance.IdentityInput)
	}{
		{"transforms listed next to identity declaration", func(in *conformance.IdentityInput) { in.TransformIDs = []string{"probe.force_stream"} }},
		{"profile_none with non-none spec", func(in *conformance.IdentityInput) {
			in.Identity = &providerspec.IdentityContract{Reason: providerspec.IdentityProfileNone}
		}},
		{"typed_builder without builder", func(in *conformance.IdentityInput) { in.Identity.Builder = "" }},
		{"typed_builder with none profile", func(in *conformance.IdentityInput) { in.Spec.TransformProfile = providerspec.ProfileNone }},
		{"unknown reason", func(in *conformance.IdentityInput) { in.Identity.Reason = "legacy" }},
		{"nil PrepareBody", func(in *conformance.IdentityInput) { in.PrepareBody = nil }},
		{"PrepareBody mutates bytes", func(in *conformance.IdentityInput) {
			in.PrepareBody = func(src []byte) ([]byte, []policy.TraceEntry, error) {
				return append([]byte{}, bytes.ToUpper(src)...), nil, nil
			}
		}},
		{"PrepareBody emits trace", func(in *conformance.IdentityInput) {
			in.PrepareBody = func(src []byte) ([]byte, []policy.TraceEntry, error) {
				return src, []policy.TraceEntry{{Name: "probe.noop", Class: policy.ClassCompat}}, nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := identityInput()
			tc.mut(&in)
			if err := conformance.CheckIdentityContract(in); err == nil {
				t.Fatalf("case %q was accepted", tc.name)
			}
		})
	}
}
