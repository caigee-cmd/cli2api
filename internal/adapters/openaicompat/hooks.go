package openaicompat

import (
	"context"
	_ "embed"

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
	legacy.SetEnginePrepare(prepareViaEngine)
}

func prepareViaEngine(ctx context.Context, body map[string]any) bool {
	return engine.ApplyOutboundMap(ctx, "openaicompat", body, TransformIDs(), legacy.PrepareBody)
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
	return engine.ApplyOutboundJSON(context.Background(), "openaicompat", src, TransformIDs(), legacy.PrepareBody)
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
