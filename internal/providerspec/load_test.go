package providerspec_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

const validSpecYAML = `
id: demo
label: Demo
runtime: in_process
dialect: openai_chat
transform_profile: none
regions:
  - id: r
    label: R
`

func TestParseValid(t *testing.T) {
	s, err := providerspec.Parse([]byte(validSpecYAML))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if s.ID != "demo" || s.Label != "Demo" {
		t.Fatalf("fields not decoded: %+v", s)
	}
	if s.Runtime != providerspec.RuntimeInProcess || s.Dialect != providerspec.DialectOpenAIChat {
		t.Fatalf("enum fields wrong: %+v", s)
	}
	if s.TransformProfile != providerspec.ProfileNone || len(s.Regions) != 1 || s.Regions[0].ID != "r" {
		t.Fatalf("profile/regions wrong: %+v", s)
	}
}

func TestParseInvalidYAML(t *testing.T) {
	if _, err := providerspec.Parse([]byte("id: [unclosed")); err == nil {
		t.Fatal("malformed YAML must error")
	}
}

func TestParseValidationFailure(t *testing.T) {
	// Decodes fine but misses required fields.
	if _, err := providerspec.Parse([]byte("id: x\nlabel: X\n")); err == nil {
		t.Fatal("spec missing runtime/dialect/regions/profile must fail validation")
	}
	// Unknown profile value.
	bad := strings.Replace(validSpecYAML, "transform_profile: none", "transform_profile: bogus", 1)
	if _, err := providerspec.Parse([]byte(bad)); err == nil {
		t.Fatal("unknown transform profile must fail validation")
	}
}

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "spec.yaml")
	if err := os.WriteFile(path, []byte(validSpecYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := providerspec.LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if s.ID != "demo" {
		t.Fatalf("loaded spec id = %q", s.ID)
	}
	if _, err := providerspec.LoadFile(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("missing file must error")
	}
}

func TestRegistryListOverwriteAndCopy(t *testing.T) {
	r := providerspec.NewRegistry()
	if got := r.List(); len(got) != 0 {
		t.Fatalf("empty registry list = %v", got)
	}

	base := providerspec.Spec{
		ID: "demo", Label: "Demo", Runtime: providerspec.RuntimeInProcess,
		Dialect: providerspec.DialectOpenAIChat, TransformProfile: providerspec.ProfileNone,
		Regions: []providerspec.Region{{ID: "r", Label: "R"}},
	}
	if err := r.Register(base); err != nil {
		t.Fatal(err)
	}

	// Invalid specs are rejected and not stored.
	if err := r.Register(providerspec.Spec{ID: "bad"}); err == nil {
		t.Fatal("invalid register must error")
	}
	if _, ok := r.Get("bad"); ok {
		t.Fatal("invalid spec must not be stored")
	}

	// Same id overwrites.
	updated := base
	updated.Label = "Demo v2"
	if err := r.Register(updated); err != nil {
		t.Fatal(err)
	}
	got, ok := r.Get("demo")
	if !ok || got.Label != "Demo v2" {
		t.Fatalf("overwrite failed: ok=%v got=%+v", ok, got)
	}
	if list := r.List(); len(list) != 1 {
		t.Fatalf("list length = %d, want 1", len(list))
	}

	// List returns a copy: mutating it must not change the registry.
	list := r.List()
	list[0].Label = "mutated"
	again := r.List()
	if again[0].Label != "Demo v2" {
		t.Fatalf("registry mutated through List copy: %+v", again[0])
	}
}
