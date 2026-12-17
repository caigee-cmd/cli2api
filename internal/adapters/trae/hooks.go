// Package trae is the v2 adapter shell for Trae CN Work (D13).
package trae

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/trae"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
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

// TransformIDs is the ordered Trae outbound transform list (C8).
func TransformIDs() []string {
	return []string{
		"trae.force_stream",
		"trae.set_function",
		"trae.reshape_messages",
		"trae.set_config_name",
		"trae.normalize_tool_choice",
		"trae.normalize_tools",
	}
}

// Hooks returns the D13 hooks for Trae.
func Hooks() providerspec.Hooks {
	return providerspec.Hooks{
		Runtime:      providerspec.RuntimeInProcess,
		TransformIDs: TransformIDs(),
	}
}

// PrepareBody applies policy transforms. Legacy returns production PrepareBody.
// Shadow diffs and prefers legacy on divergence; v2 trusts the transform chain.
func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	mode := engine.ForProvider("trae")
	if mode == engine.ModeLegacy {
		return legacy.PrepareBody(src, ""), nil, nil
	}
	out, trace, err := policy.ApplyJSON(src, TransformIDs())
	if err != nil {
		return legacy.PrepareBody(src, ""), nil, err
	}
	if mode == engine.ModeV2 {
		return out, trace, nil
	}
	legacyOut := legacy.PrepareBody(src, "")
	_ = engine.DiffBodies("trae", legacyOut, out)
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
	policy.MustRegister("trae.force_stream", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		detail := "omit→true"
		if v, ok := body["stream"]; ok && v != true {
			detail = "protocol_override"
		}
		body["stream"] = true
		return policy.TraceEntry{Name: "trae.force_stream", Class: policy.ClassProtocol, Detail: detail}
	})
	policy.MustRegister("trae.set_function", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		detail := "protocol"
		if existing, ok := body["function"].(string); ok && strings.TrimSpace(existing) != "" && existing != legacy.Function {
			detail = "protocol_override"
		}
		body["function"] = legacy.Function
		return policy.TraceEntry{Name: "trae.set_function", Class: policy.ClassProtocol, Detail: detail}
	})
	policy.MustRegister("trae.reshape_messages", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		reshapeMessages(body)
		return policy.TraceEntry{Name: "trae.reshape_messages", Class: policy.ClassProtocol, Detail: "tool_calls+content parts"}
	})
	policy.MustRegister("trae.set_config_name", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		model, _ := body["model"].(string)
		model = strings.TrimSpace(model)
		detail := "client"
		if model == "" {
			model = legacy.DefaultModel
			detail = "protocol_required:" + model
		}
		body["config_name"] = model
		body["model"] = model
		return policy.TraceEntry{Name: "trae.set_config_name", Class: policy.ClassProtocol, Detail: detail}
	})
	policy.MustRegister("trae.normalize_tool_choice", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.NormalizeToolChoice(body)
		return policy.TraceEntry{Name: "trae.normalize_tool_choice", Class: policy.ClassProtocol}
	})
	policy.MustRegister("trae.normalize_tools", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		legacy.NormalizeTools(body)
		return policy.TraceEntry{Name: "trae.normalize_tools", Class: policy.ClassProtocol}
	})
}

// reshapeMessages mirrors legacy PrepareBody message rewrites so v2 Trace stays
// aligned without importing the whole helper.
func reshapeMessages(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	for _, mi := range msgs {
		m, ok := mi.(map[string]any)
		if !ok {
			continue
		}
		role, _ := m["role"].(string)
		if strings.EqualFold(role, "assistant") {
			if tcs, ok := m["tool_calls"].([]any); ok {
				kept := make([]any, 0, len(tcs))
				for _, tci := range tcs {
					tc, ok := tci.(map[string]any)
					if !ok {
						continue
					}
					if fn, ok := tc["function"].(map[string]any); ok {
						tc["function_call"] = fn
						delete(tc, "function")
					}
					if fc, ok := tc["function_call"].(map[string]any); ok {
						name, _ := fc["name"].(string)
						if strings.TrimSpace(name) == "" {
							continue
						}
					}
					kept = append(kept, tc)
				}
				if len(kept) == 0 {
					delete(m, "tool_calls")
				} else {
					m["tool_calls"] = kept
				}
			}
		}
		content, present := m["content"]
		if !present || content == nil {
			continue
		}
		if text, ok := content.(string); ok {
			m["content"] = []any{map[string]any{"type": "text", "text": text}}
		}
	}
}
