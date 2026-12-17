package policy_test

import (
	"encoding/json"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
)

func TestTransformsForProfile(t *testing.T) {
	none, err := policy.TransformsForProfile(policy.ProfileNone)
	if err != nil {
		t.Fatalf("none profile: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("none profile must list no transforms, got %v", none)
	}

	compat, err := policy.TransformsForProfile(policy.ProfileCompat)
	if err != nil {
		t.Fatalf("compat profile: %v", err)
	}
	if len(compat) != 1 || compat[0] != "workbuddy.cache_retention" {
		t.Fatalf("compat profile mismatch: %v", compat)
	}

	strict, err := policy.TransformsForProfile(policy.ProfileStrict)
	if err != nil {
		t.Fatalf("strict profile: %v", err)
	}
	wantStrict := []string{
		"workbuddy.force_stream",
		"workbuddy.normalize_tool_choice",
		"workbuddy.normalize_tools",
		"workbuddy.drop_empty_tools",
		"workbuddy.merge_adjacent_tool_calls",
		"workbuddy.repair_tool_sequence",
		"workbuddy.normalize_empty_content",
		"workbuddy.normalize_developer_roles",
		"workbuddy.ensure_leading_system",
		"workbuddy.sanitize_openai_wire",
		"workbuddy.sanitize_waf",
	}
	if len(strict) != len(wantStrict) {
		t.Fatalf("strict profile length = %d, want %d (%v)", len(strict), len(wantStrict), strict)
	}
	for i, want := range wantStrict {
		if strict[i] != want {
			t.Fatalf("strict[%d] = %q, want %q (full: %v)", i, strict[i], want, strict)
		}
	}

	if _, err := policy.TransformsForProfile(policy.Profile("bogus")); err == nil {
		t.Fatal("unknown profile must error")
	}

	// The returned slice is a copy: mutating it must not corrupt the registry.
	strict[0] = "mutated"
	again, err := policy.TransformsForProfile(policy.ProfileStrict)
	if err != nil {
		t.Fatalf("strict profile re-read: %v", err)
	}
	if again[0] != wantStrict[0] {
		t.Fatalf("profile registry mutated through returned slice: %v", again)
	}
}

func TestRegisterValidation(t *testing.T) {
	if err := policy.Register("  ", policy.ClassProtocol, func(map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	}); err == nil {
		t.Fatal("empty name must be rejected")
	}
	if err := policy.Register("test.nil-fn", policy.ClassProtocol, nil); err == nil {
		t.Fatal("nil transform must be rejected")
	}
	if err := policy.Register("test.bad-class", policy.Class("invent"), func(map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	}); err == nil {
		t.Fatal("unknown class must be rejected")
	}
	if err := policy.Register("test.operator", policy.ClassOperator, func(map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	}); err == nil {
		t.Fatal("operator class must be rejected")
	}

	// Trimmed name and both allowed classes register successfully.
	if err := policy.Register("  test.protocol.ok  ", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	}); err != nil {
		t.Fatalf("protocol registration: %v", err)
	}
	if err := policy.Register("test.compat.ok", policy.ClassCompat, func(body map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	}); err != nil {
		t.Fatalf("compat registration: %v", err)
	}
}

func TestMustRegisterPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("MustRegister must panic on invalid registration")
		}
	}()
	policy.MustRegister("test.must.bad", policy.ClassOperator, func(map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	})
}

func TestApplyOrderTraceAndDefaults(t *testing.T) {
	const nameA = "test.apply.a"
	const nameB = "test.apply.b"
	if err := policy.Register(nameA, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		body["a"] = true
		return policy.TraceEntry{} // empty entry: name/class default from registration
	}); err != nil {
		t.Fatal(err)
	}
	if err := policy.Register(nameB, policy.ClassCompat, func(body map[string]any) policy.TraceEntry {
		body["b"] = "yes"
		return policy.TraceEntry{Name: "custom-b", Class: policy.ClassCompat, Detail: "explicit"}
	}); err != nil {
		t.Fatal(err)
	}

	body, trace, err := policy.Apply(nil, []string{nameA, nameB})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if body["a"] != true || body["b"] != "yes" {
		t.Fatalf("transforms did not mutate body: %v", body)
	}
	if len(trace) != 2 {
		t.Fatalf("trace length = %d, want 2: %+v", len(trace), trace)
	}
	if trace[0].Name != nameA || trace[0].Class != policy.ClassProtocol {
		t.Fatalf("defaulted entry wrong: %+v", trace[0])
	}
	if trace[1].Name != "custom-b" || trace[1].Class != policy.ClassCompat || trace[1].Detail != "explicit" {
		t.Fatalf("explicit entry wrong: %+v", trace[1])
	}
}

func TestApplyUnknownTransformKeepsPriorTrace(t *testing.T) {
	const name = "test.apply.known"
	if err := policy.Register(name, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		return policy.TraceEntry{}
	}); err != nil {
		t.Fatal(err)
	}
	body, trace, err := policy.Apply(map[string]any{"x": 1}, []string{name, "test.apply.missing"})
	if err == nil {
		t.Fatal("unknown transform must error")
	}
	if body["x"] != 1 {
		t.Fatalf("body mutated before failure: %v", body)
	}
	if len(trace) != 1 || trace[0].Name != name {
		t.Fatalf("prior trace must be returned, got %+v", trace)
	}
}

func TestApplyRejectsOperatorEmission(t *testing.T) {
	const name = "test.apply.operator-emits"
	if err := policy.Register(name, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		return policy.TraceEntry{Class: policy.ClassOperator}
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := policy.Apply(map[string]any{}, []string{name}); err == nil {
		t.Fatal("operator-class emission must fail Apply")
	}
}

func TestApplyJSON(t *testing.T) {
	// Empty source is a no-op without touching the registry.
	out, trace, err := policy.ApplyJSON(nil, nil)
	if err != nil || len(out) != 0 || trace != nil {
		t.Fatalf("empty source: out=%q trace=%v err=%v", out, trace, err)
	}

	// Invalid JSON is returned verbatim and never errors (lenient parse).
	bad := []byte("{not json")
	out, trace, err = policy.ApplyJSON(bad, []string{"test.apply.a"})
	if err != nil || string(out) != string(bad) || trace != nil {
		t.Fatalf("invalid JSON: out=%q trace=%v err=%v", out, trace, err)
	}

	const name = "test.apply.json"
	if err := policy.Register(name, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		body["patched"] = true
		return policy.TraceEntry{}
	}); err != nil {
		t.Fatal(err)
	}
	src := []byte(`{"model":"gpt-x","n":1}`)
	out, trace, err = policy.ApplyJSON(src, []string{name})
	if err != nil {
		t.Fatalf("ApplyJSON: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if decoded["model"] != "gpt-x" || decoded["n"] != float64(1) || decoded["patched"] != true {
		t.Fatalf("unexpected output: %s", out)
	}
	if len(trace) != 1 || trace[0].Name != name {
		t.Fatalf("trace wrong: %+v", trace)
	}

	// Unknown transform surfaces the error with nil output.
	out, _, err = policy.ApplyJSON(src, []string{"test.apply.missing"})
	if err == nil || out != nil {
		t.Fatalf("unknown transform: out=%q err=%v", out, err)
	}
}

func TestHasOperator(t *testing.T) {
	if policy.HasOperator(nil) {
		t.Fatal("nil trace must not contain operator")
	}
	if policy.HasOperator([]policy.TraceEntry{{Name: "a", Class: policy.ClassProtocol}}) {
		t.Fatal("protocol entry is not operator")
	}
	if !policy.HasOperator([]policy.TraceEntry{
		{Name: "a", Class: policy.ClassProtocol},
		{Name: "b", Class: policy.ClassOperator},
	}) {
		t.Fatal("operator entry must be detected")
	}
}

func TestRegisterDuplicateOverwrites(t *testing.T) {
	const name = "test.duplicate"
	first := func(body map[string]any) policy.TraceEntry {
		body["v"] = 1
		return policy.TraceEntry{}
	}
	second := func(body map[string]any) policy.TraceEntry {
		body["v"] = 2
		return policy.TraceEntry{}
	}
	if err := policy.Register(name, policy.ClassProtocol, first); err != nil {
		t.Fatal(err)
	}
	if err := policy.Register(name, policy.ClassCompat, second); err != nil {
		t.Fatal(err)
	}
	body, _, err := policy.Apply(map[string]any{}, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	if body["v"] != 2 {
		t.Fatalf("duplicate registration must overwrite, got %v", body["v"])
	}
}
