// Package workbuddy is the v2 adapter shell for WorkBuddy (Gate0 / D13).
// Business logic stays in internal/providers/workbuddy; this package owns
// Spec + Transform registration + Hooks wiring.
package workbuddy

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"os"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/workbuddy"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

//go:embed spec.yaml
var specYAML []byte

func init() {
	registerTransforms()
}

// Spec returns the embedded Provider Spec.
func Spec() (providerspec.Spec, error) {
	return providerspec.Parse(specYAML)
}

// TransformIDs is the ordered WorkBuddy outbound transform list (C8).
func TransformIDs() []string {
	ids := []string{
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
	if strings.TrimSpace(os.Getenv("CLI2API_WORKBUDDY_CACHE_RETENTION")) != "" {
		ids = append([]string{"workbuddy.cache_retention"}, ids...)
	}
	return ids
}

// Hooks returns the D13 hooks for WorkBuddy.
func Hooks() providerspec.Hooks {
	return providerspec.Hooks{
		Runtime:      providerspec.RuntimeInProcess,
		TransformIDs: TransformIDs(),
	}
}

// PrepareBody applies policy transforms. Legacy returns the production helper
// only. Shadow diffs against legacy and prefers legacy on divergence. V2 trusts
// the transform chain (parity covered by TestPrepareBodyMatchesLegacy).
func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	mode := engine.ForProvider("workbuddy")
	if mode == engine.ModeLegacy {
		return legacy.PrepareBody(src), nil, nil
	}
	out, trace, err := policy.ApplyJSON(src, TransformIDs())
	if err != nil {
		return legacy.PrepareBody(src), nil, err
	}
	if mode == engine.ModeV2 {
		return out, trace, nil
	}
	legacyOut := legacy.PrepareBody(src)
	_ = engine.DiffBodies("workbuddy", legacyOut, out)
	if !bytes.Equal(compactJSON(out), compactJSON(legacyOut)) {
		return legacyOut, trace, nil
	}
	return out, trace, nil
}

func compactJSON(b []byte) []byte {
	var buf bytes.Buffer
	if json.Compact(&buf, b) != nil {
		return b
	}
	return buf.Bytes()
}

func registerTransforms() {
	policy.MustRegister("workbuddy.force_stream", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		detail := "omit→true"
		if v, ok := body["stream"]; ok && v != true {
			detail = "protocol_override"
		}
		body["stream"] = true
		return policy.TraceEntry{Name: "workbuddy.force_stream", Class: policy.ClassProtocol, Detail: detail}
	})
	policy.MustRegister("workbuddy.cache_retention", policy.ClassCompat, func(body map[string]any) policy.TraceEntry {
		def := strings.TrimSpace(os.Getenv("CLI2API_WORKBUDDY_CACHE_RETENTION"))
		if def == "" {
			return policy.TraceEntry{Name: "workbuddy.cache_retention", Class: policy.ClassCompat, Detail: "skipped"}
		}
		if raw, ok := body["cache_retention"].(string); ok && strings.TrimSpace(raw) != "" {
			return policy.TraceEntry{Name: "workbuddy.cache_retention", Class: policy.ClassCompat, Detail: "kept client"}
		}
		body["cache_retention"] = def
		return policy.TraceEntry{Name: "workbuddy.cache_retention", Class: policy.ClassCompat, Detail: def}
	})
	policy.MustRegister("workbuddy.normalize_tool_choice", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.NormalizeToolChoice(body)
		return policy.TraceEntry{Name: "workbuddy.normalize_tool_choice", Class: policy.ClassProtocol, Detail: "tool_choice string form"}
	})
	policy.MustRegister("workbuddy.normalize_tools", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.NormalizeTools(body)
		return policy.TraceEntry{Name: "workbuddy.normalize_tools", Class: policy.ClassProtocol, Detail: "openai tools shape"}
	})
	policy.MustRegister("workbuddy.drop_empty_tools", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.DropEmptyTools(body)
		return policy.TraceEntry{Name: "workbuddy.drop_empty_tools", Class: policy.ClassProtocol, Detail: "drop empty tools"}
	})
	policy.MustRegister("workbuddy.merge_adjacent_tool_calls", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.MergeAdjacentToolCalls(body)
		return policy.TraceEntry{Name: "workbuddy.merge_adjacent_tool_calls", Class: policy.ClassProtocol, Detail: "merge adjacent tool_calls"}
	})
	policy.MustRegister("workbuddy.repair_tool_sequence", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.RepairToolSequence(body)
		return policy.TraceEntry{Name: "workbuddy.repair_tool_sequence", Class: policy.ClassProtocol, Detail: "repair tool rounds"}
	})
	policy.MustRegister("workbuddy.normalize_empty_content", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.NormalizeEmptyMessageContent(body)
		return policy.TraceEntry{Name: "workbuddy.normalize_empty_content", Class: policy.ClassProtocol, Detail: "empty content"}
	})
	policy.MustRegister("workbuddy.normalize_developer_roles", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.NormalizeDeveloperRoles(body)
		return policy.TraceEntry{Name: "workbuddy.normalize_developer_roles", Class: policy.ClassProtocol, Detail: "developer→system"}
	})
	policy.MustRegister("workbuddy.ensure_leading_system", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.EnsureLeadingSystem(body)
		return policy.TraceEntry{Name: "workbuddy.ensure_leading_system", Class: policy.ClassProtocol, Detail: "protocol 11128"}
	})
	policy.MustRegister("workbuddy.sanitize_openai_wire", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		translate.SanitizeOpenAIWireMessages(body)
		return policy.TraceEntry{Name: "workbuddy.sanitize_openai_wire", Class: policy.ClassProtocol}
	})
	policy.MustRegister("workbuddy.sanitize_waf", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.SanitizeWAFKeywords(body)
		return policy.TraceEntry{Name: "workbuddy.sanitize_waf", Class: policy.ClassProtocol, Detail: "WAF keyword scrub"}
	})
}
