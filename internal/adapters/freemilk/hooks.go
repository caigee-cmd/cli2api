package freemilk

import (
	"context"
	_ "embed"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	legacy "github.com/caigee-cmd/cli2api/internal/providers/freemilk"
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
	return engine.ApplyOutboundMap(ctx, "freemilk", body, TransformIDs(), legacy.PrepareBody)
}

func Spec() (providerspec.Spec, error) {
	return providerspec.Parse(specYAML)
}

func TransformIDs() []string {
	return []string{
		"freemilk.sanitize_openai_wire",
		"freemilk.force_stream",
	}
}

func Hooks() providerspec.Hooks {
	return providerspec.Hooks{Runtime: providerspec.RuntimeInProcess, TransformIDs: TransformIDs()}
}

func PrepareBody(src []byte) ([]byte, []policy.TraceEntry, error) {
	return engine.ApplyOutboundJSON(context.Background(), "freemilk", src, TransformIDs(), legacy.PrepareBody)
}

func registerTransforms() {
	policy.MustRegister("freemilk.sanitize_openai_wire", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		translate.SanitizeOpenAIWireMessages(body)
		return policy.TraceEntry{Name: "freemilk.sanitize_openai_wire", Class: policy.ClassProtocol, Detail: "tool_result_*"}
	})
	policy.MustRegister("freemilk.force_stream", policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		detail := "omit→true"
		if v, ok := body["stream"]; ok && v != true {
			detail = "protocol_override"
		}
		body["stream"] = true
		return policy.TraceEntry{Name: "freemilk.force_stream", Class: policy.ClassProtocol, Detail: detail}
	})
}
