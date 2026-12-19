package providerspec_test

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

func TestValidateRequiresFields(t *testing.T) {
	err := (providerspec.Spec{ID: "x"}).Validate()
	if err == nil {
		t.Fatal("expected validation error")
	}
	s := providerspec.Spec{
		ID: "x", Label: "X", Runtime: providerspec.RuntimeInProcess,
		Dialect: providerspec.DialectOpenAIChat, TransformProfile: providerspec.ProfileNone,
		Regions: []providerspec.Region{{ID: "r", Label: "R"}},
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsContradictoryCapabilities(t *testing.T) {
	s := providerspec.Spec{
		ID: "x", Label: "X", Runtime: providerspec.RuntimeInProcess,
		Dialect: providerspec.DialectOpenAIChat, TransformProfile: providerspec.ProfileCompat,
		Regions:      []providerspec.Region{{ID: "r", Label: "R"}},
		Capabilities: providerspec.Capabilities{Stream: true},
	}
	if err := s.Validate(); err == nil {
		t.Fatal("stream without chat must fail validation")
	}
	s.Capabilities = providerspec.Capabilities{Chat: true, BrowserLogin: true}
	if err := s.Validate(); err == nil {
		t.Fatal("browser_login without login must fail validation")
	}
	s.Capabilities = providerspec.Capabilities{Chat: true, Stream: true, Login: true, BrowserLogin: true}
	if err := s.Validate(); err != nil {
		t.Fatalf("consistent capabilities rejected: %v", err)
	}
}

func TestRegistryRoundTrip(t *testing.T) {
	r := providerspec.NewRegistry()
	s := providerspec.Spec{
		ID: "demo", Label: "Demo", Runtime: providerspec.RuntimeInProcess,
		Dialect: providerspec.DialectOpenAIChat, TransformProfile: providerspec.ProfileCompat,
		Regions: []providerspec.Region{{ID: "r", Label: "R"}},
	}
	if err := r.Register(s); err != nil {
		t.Fatal(err)
	}
	got, ok := r.Get("demo")
	if !ok || got.Label != "Demo" {
		t.Fatalf("got=%+v ok=%v", got, ok)
	}
}
