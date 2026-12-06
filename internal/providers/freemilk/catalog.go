package freemilk

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Models lists the hosted chat-completions models. Responses and Anthropic
// models from the same catalog are omitted because this adapter does not
// speak those wires.
func (c *Client) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	_ = ctx
	_ = accountID
	out := make([]providers.ModelInfo, 0, len(hostedModels))
	for _, model := range hostedModels {
		if model.Format != "chat_completions" {
			continue
		}
		info := providers.ModelInfo{
			NativeModel: model.ID,
			PublicModel: model.ID,
			DisplayName: model.Name,
			Free:        model.Free,
			Capabilities: providers.ModelCapabilities{
				ContextWindow: model.ContextWindow,
				Tools:         true,
				Images:        model.Images,
				Reasoning:     model.Reasoning,
			},
		}
		if model.Reasoning {
			levels := []string{"low", "medium", "high"}
			info.Capabilities.ReasoningOptions = levels
			info.Capabilities.ReasoningOptionValues = levels
			info.Capabilities.ReasoningDefault = "high"
			info.Capabilities.ReasoningWire = providers.ReasoningWireFlatEffort
			info.Capabilities.CanDisableThinking = true
		}
		out = append(out, info)
	}
	return out, nil
}

func modeFor(model string) (string, bool) {
	hosted, ok := modelByID(model)
	if !ok || hosted.Mode == "" || hosted.Format != "chat_completions" {
		return "", false
	}
	return hosted.Mode, true
}
