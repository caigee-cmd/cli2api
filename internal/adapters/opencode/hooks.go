package opencode

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/opencode"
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

func TransformIDs() []string {
	return []string{
		"opencode.sanitize_openai_wire",
		"opencode.rewrite_developer_roles",
		"opencode.force_stream",
	}
}

func Hooks() providerspec.Hooks {
	return providerspec.Hooks{Runtime: providerspec.RuntimeInProcess, TransformIDs: TransformIDs()}
}

func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	mode := engine.ForProvider("opencode")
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
	_ = engine.DiffBodies("opencode", legacyOut, out)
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
	policy.MustRegister("opencode.sanitize_openai_wire", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		translate.SanitizeOpenAIWireMessages(body)
		return policy.TraceEntry{Name: "opencode.sanitize_openai_wire", Class: policy.ClassProtocol, Detail: "tool_result_*"}
	})
	policy.MustRegister("opencode.rewrite_developer_roles", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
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
		return policy.TraceEntry{Name: "opencode.rewrite_developer_roles", Class: policy.ClassProtocol, Detail: "developer→system"}
	})
	policy.MustRegister("opencode.force_stream", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		detail := "omit→true"
		if v, ok := body["stream"]; ok && v != true {
			detail = "protocol_override"
		}
		body["stream"] = true
		return policy.TraceEntry{Name: "opencode.force_stream", Class: policy.ClassProtocol, Detail: detail}
	})
}
