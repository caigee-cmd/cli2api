package openaicompat

import (
	"bytes"
	_ "embed"
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/openaicompat"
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
		"openaicompat.sanitize_openai_wire",
		"openaicompat.force_stream",
	}
}

func Hooks() providerspec.Hooks {
	return providerspec.Hooks{Runtime: providerspec.RuntimeInProcess, TransformIDs: TransformIDs()}
}

func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	mode := engine.ForProvider("openaicompat")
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
	_ = engine.DiffBodies("openaicompat", legacyOut, out)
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
	policy.MustRegister("openaicompat.sanitize_openai_wire", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		translate.SanitizeOpenAIWireMessages(body)
		return policy.TraceEntry{Name: "openaicompat.sanitize_openai_wire", Class: policy.ClassProtocol, Detail: "tool_result_*"}
	})
	policy.MustRegister("openaicompat.force_stream", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		detail := "omit→true"
		if v, ok := body["stream"]; ok && v != true {
			detail = "protocol_override"
		}
		body["stream"] = true
		return policy.TraceEntry{Name: "openaicompat.force_stream", Class: policy.ClassProtocol, Detail: detail}
	})
}
