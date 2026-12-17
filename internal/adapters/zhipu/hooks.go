package zhipu

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/zhipu"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

//go:embed spec.yaml
var specYAML []byte

func init() {
	registerTransforms()
}

func Spec() (providerspec.Spec, error) {
	return providerspec.Parse(specYAML)
}

// TransformIDs is the ordered Zhipu outbound transform list for the []byte
// PrepareBody surface (typed ChatRequest still uses buildChatBody).
func TransformIDs() []string {
	return []string{
		"zhipu.force_stream",
		"zhipu.sanitize_openai_wire",
		"zhipu.rewrite_developer_roles",
	}
}

func Hooks() providerspec.Hooks {
	return providerspec.Hooks{Runtime: providerspec.RuntimeInProcess, TransformIDs: TransformIDs()}
}

// PrepareBody applies policy transforms. Legacy returns the production helper
// only. Shadow diffs against legacy and prefers legacy on divergence.
func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	mode := engine.ForProvider("zhipu")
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
	_ = engine.DiffBodies("zhipu", legacyOut, out)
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
	policy.MustRegister("zhipu.force_stream", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		detail := "omit→true"
		if v, ok := body["stream"]; ok && v != true {
			detail = "protocol_override"
		}
		body["stream"] = true
		return policy.TraceEntry{Name: "zhipu.force_stream", Class: policy.ClassProtocol, Detail: detail}
	})
	policy.MustRegister("zhipu.sanitize_openai_wire", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		translate.SanitizeOpenAIWireMessages(body)
		return policy.TraceEntry{Name: "zhipu.sanitize_openai_wire", Class: policy.ClassProtocol, Detail: "tool_result_*"}
	})
	policy.MustRegister("zhipu.rewrite_developer_roles", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		msgs, _ := body["messages"].([]any)
		for _, mi := range msgs {
			m, ok := mi.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)
			if strings.EqualFold(strings.TrimSpace(role), "developer") {
				m["role"] = "system"
			}
		}
		return policy.TraceEntry{Name: "zhipu.rewrite_developer_roles", Class: policy.ClassProtocol, Detail: "developer→system"}
	})
}
