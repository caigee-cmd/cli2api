package translate

import (
	"encoding/json"
	"fmt"
	"strings"
)

// AnthropicJSONToSSE converts a non-streaming Anthropic Messages response into
// the event sequence a streaming client expects. It is used only when a custom
// Anthropic upstream ignores stream=true and returns application/json; the
// normal native path relays the upstream SSE untouched.
func AnthropicJSONToSSE(raw []byte, fallbackModel string) ([]byte, error) {
	var message map[string]any
	if err := json.Unmarshal(raw, &message); err != nil {
		return nil, fmt.Errorf("decode anthropic message: %w", err)
	}
	if kind, _ := message["type"].(string); kind == "error" {
		return []byte(anthropicSSEEvent("error", message)), nil
	}
	if message["model"] == nil && strings.TrimSpace(fallbackModel) != "" {
		message["model"] = strings.TrimSpace(fallbackModel)
	}
	content, _ := message["content"].([]any)
	usage, _ := message["usage"].(map[string]any)
	startMessage := cloneMap(message)
	startMessage["content"] = []any{}
	startMessage["stop_reason"] = nil
	startMessage["stop_sequence"] = nil
	startMessage["usage"] = usage
	var out strings.Builder
	out.WriteString(anthropicSSEEvent("message_start", map[string]any{
		"type":    "message_start",
		"message": startMessage,
	}))
	for index, block := range content {
		blockMap, ok := block.(map[string]any)
		if !ok {
			continue
		}
		blockType, _ := blockMap["type"].(string)
		startBlock := map[string]any{"type": blockType}
		switch blockType {
		case "text":
			startBlock["text"] = ""
		case "thinking":
			startBlock["thinking"] = ""
			startBlock["signature"] = ""
		case "tool_use":
			startBlock["id"] = blockMap["id"]
			startBlock["name"] = blockMap["name"]
			startBlock["input"] = map[string]any{}
		default:
			// Unknown block types are passed through once; a client that knows
			// the type can consume it, and one that does not ignores it.
		}
		out.WriteString(anthropicSSEEvent("content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         index,
			"content_block": startBlock,
		}))
		switch blockType {
		case "text":
			out.WriteString(anthropicSSEEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": index,
				"delta": map[string]any{"type": "text_delta", "text": blockMap["text"]},
			}))
		case "thinking":
			out.WriteString(anthropicSSEEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": index,
				"delta": map[string]any{"type": "thinking_delta", "thinking": blockMap["thinking"]},
			}))
			if signature, _ := blockMap["signature"].(string); signature != "" {
				out.WriteString(anthropicSSEEvent("content_block_delta", map[string]any{
					"type": "content_block_delta", "index": index,
					"delta": map[string]any{"type": "signature_delta", "signature": signature},
				}))
			}
		case "tool_use":
			input, _ := json.Marshal(blockMap["input"])
			out.WriteString(anthropicSSEEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": index,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)},
			}))
		default:
			out.WriteString(anthropicSSEEvent("content_block_delta", map[string]any{
				"type": "content_block_delta", "index": index,
				"delta": blockMap,
			}))
		}
		out.WriteString(anthropicSSEEvent("content_block_stop", map[string]any{
			"type": "content_block_stop", "index": index,
		}))
	}
	messageDelta := map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   message["stop_reason"],
			"stop_sequence": message["stop_sequence"],
		},
	}
	if usage != nil {
		messageDelta["usage"] = usage
	}
	out.WriteString(anthropicSSEEvent("message_delta", messageDelta))
	out.WriteString(anthropicSSEEvent("message_stop", map[string]any{"type": "message_stop"}))
	return []byte(out.String()), nil
}

func anthropicSSEEvent(event string, payload any) string {
	encoded, _ := json.Marshal(payload)
	return "event: " + event + "\ndata: " + string(encoded) + "\n\n"
}

func cloneMap(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	clone := make(map[string]any, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}
