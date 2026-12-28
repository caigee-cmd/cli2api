package minimaxcode

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

const defaultMaxTokens = 8192

// buildChatBody translates an OpenAI chat request into the Anthropic Messages
// body the MiniMax Code gateway expects.
func buildChatBody(req translate.ChatRequest, model string, outputMaximum ...int) (map[string]any, error) {
	systemParts := []string{}
	messages := make([]any, 0, len(req.Messages))
	for _, msg := range req.Messages {
		switch msg.Role {
		case "system", "developer":
			if text := messageText(msg.Content); strings.TrimSpace(text) != "" {
				systemParts = append(systemParts, text)
			}
			continue
		case "tool", "function":
			// Pass-through: drop id-less tool_result rather than invent "tool".
			toolUseID := first(msg.ToolCallID, msg.Name)
			if toolUseID == "" {
				continue
			}
			result := map[string]any{
				"type": "tool_result", "tool_use_id": toolUseID,
				"content": toolResultContent(msg),
			}
			if msg.ToolResultIsError {
				result["is_error"] = true
			}
			messages = append(messages, map[string]any{
				"role":    "user",
				"content": []any{result},
			})
			continue
		case "assistant":
			blocks := make([]any, 0)
			if text := messageText(msg.Content); strings.TrimSpace(text) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
			if len(msg.ToolCalls) > 0 {
				var calls []map[string]any
				if json.Unmarshal(msg.ToolCalls, &calls) == nil {
					for _, call := range calls {
						id, _ := call["id"].(string)
						function, _ := call["function"].(map[string]any)
						name, _ := function["name"].(string)
						if strings.TrimSpace(name) == "" {
							// Pass-through: drop nameless tool_use rather than invent "tool".
							continue
						}
						arguments, _ := function["arguments"].(string)
						var input any = map[string]any{}
						if arguments != "" {
							_ = json.Unmarshal([]byte(arguments), &input)
						}
						blocks = append(blocks, map[string]any{"type": "tool_use", "id": first(id, newToolID()), "name": name, "input": input})
					}
				}
			}
			if len(blocks) > 0 {
				messages = append(messages, map[string]any{"role": "assistant", "content": blocks})
			}
			continue
		default:
			messages = append(messages, map[string]any{"role": "user", "content": contentBlocks(msg.Content)})
		}
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": requestMaxTokens(req, outputMaximum...),
		"messages":   messages,
	}
	if len(systemParts) > 0 {
		body["system"] = strings.Join(systemParts, "\n\n")
	}
	if req.Stream {
		body["stream"] = true
	}
	applyRequestOptions(body, req)
	if len(req.Tools) > 0 {
		var tools []map[string]any
		if json.Unmarshal(req.Tools, &tools) == nil {
			anthropicTools := make([]any, 0, len(tools))
			for _, tool := range tools {
				typ, _ := tool["type"].(string)
				function, _ := tool["function"].(map[string]any)
				name, _ := function["name"].(string)
				if typ != "function" || name == "" {
					continue
				}
				description, _ := function["description"].(string)
				params := function["parameters"]
				if params == nil {
					params = map[string]any{"type": "object", "properties": map[string]any{}}
				}
				entry := map[string]any{"name": name, "input_schema": params}
				if description != "" {
					entry["description"] = description
				}
				anthropicTools = append(anthropicTools, entry)
			}
			choice, sendTools := anthropicToolChoice(req.ToolChoice, req.ParallelToolCalls)
			if len(anthropicTools) > 0 && sendTools {
				body["tools"] = anthropicTools
			}
			if len(anthropicTools) > 0 && choice != nil {
				body["tool_choice"] = choice
			}
		}
	}
	return body, nil
}

func applyRequestOptions(body map[string]any, req translate.ChatRequest) {
	if value, ok := jsonNumber(req.Temperature); ok {
		body["temperature"] = value
	}
	if value, ok := jsonNumber(req.TopP); ok {
		body["top_p"] = value
	}
	if stops := jsonStrings(req.Stop); len(stops) > 0 {
		body["stop_sequences"] = stops
	}
}

// applyReasoning writes the provider-native thinking controls and returns the
// neutral reasoning level actually sent upstream. The two MiniMax model
// families need different wires:
//   - switchable models use thinking.type=adaptive/disabled;
//   - forced-on models always use adaptive thinking and select depth through
//     output_config.effort.
//
// An explicit reasoning_effort=none is not promoted to a deeper level: for a
// forced-on model it degrades to the cheapest thinking tier, while a
// switchable model is sent disabled.
func applyReasoning(body map[string]any, req translate.ChatRequest, caps providers.ModelCapabilities) string {
	delete(body, "thinking")
	delete(body, "output_config")
	if !caps.Reasoning {
		return ""
	}
	intent := providers.ParseReasoningIntent(req)
	if intent.Level == "" && len(req.ReasoningBudgetTokens) > 0 {
		intent.Level = reasoningBudgetLevel(req.ReasoningBudgetTokens)
	}
	level := resolveMiniMaxReasoning(intent.Level, caps)
	switch caps.ReasoningType {
	case "toggle":
		if level == "" {
			// Pass-through: omit invents nothing on switchable models.
			return ""
		}
		if level == "none" {
			if caps.CanDisableThinking {
				body["thinking"] = map[string]any{"type": "disabled"}
				return "none"
			}
			level = toggleThinkingLevel(caps)
		}
		body["thinking"] = map[string]any{"type": "adaptive"}
		return level
	case "effort":
		if level == "" {
			// Pass-through: do not invent catalog/console defaults. onlyReasoning
			// models (CanDisableThinking=false) still lock via LockedReasoningDefault.
			level = providers.LockedReasoningDefault(caps)
			if level == "" {
				return ""
			}
		} else if level == "none" {
			level = providers.LowestThinkingOption(caps)
			if level == "" {
				level = toggleThinkingLevel(caps)
			}
		}
		body["thinking"] = map[string]any{"type": "adaptive"}
		body["output_config"] = map[string]any{"effort": level}
		return level
	default:
		// No declared wire: leave thinking out instead of guessing a field the
		// upstream may reject.
		return ""
	}
}

func resolveMiniMaxReasoning(requested string, caps providers.ModelCapabilities) string {
	if caps.ReasoningType != "toggle" {
		return providers.ResolveReasoningLevel(requested, caps)
	}
	level := providers.NormalizeReasoningLevel(requested)
	if level == "none" {
		if caps.CanDisableThinking {
			return "none"
		}
		return toggleThinkingLevel(caps)
	}
	if level == "" {
		// Pass-through unless onlyReasoning locks the model on.
		if !caps.CanDisableThinking {
			return toggleThinkingLevel(caps)
		}
		return ""
	}
	// A switchable model has only on/off. Any requested depth means adaptive
	// thinking; it must not fall through the generic ladder and accidentally
	// resolve "low" to "none".
	return toggleThinkingLevel(caps)
}

func toggleThinkingLevel(caps providers.ModelCapabilities) string {
	if option := providers.LowestThinkingOption(caps); option != "" {
		return option
	}
	return "medium"
}

func reasoningBudgetLevel(raw json.RawMessage) string {
	var budget int
	if json.Unmarshal(raw, &budget) != nil || budget <= 0 {
		return ""
	}
	return providers.ReasoningLevelFromThinkingBudget(budget)
}

func jsonNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return 0, false
	}
	var value float64
	if json.Unmarshal(raw, &value) == nil {
		return value, true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil && strings.TrimSpace(text) != "" {
		if value, err := strconv.ParseFloat(strings.TrimSpace(text), 64); err == nil {
			return value, true
		}
	}
	return 0, false
}

func jsonStrings(raw json.RawMessage) []string {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		if text := strings.TrimSpace(single); text != "" {
			return []string{text}
		}
		return nil
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		out := make([]string, 0, len(list))
		for _, item := range list {
			if text := strings.TrimSpace(item); text != "" {
				out = append(out, text)
			}
		}
		return out
	}
	return nil
}

// anthropicToolChoice translates an OpenAI tool_choice value into the
// Anthropic Messages equivalent. The bool is false only for "none", where the
// tool definitions themselves are omitted so the model cannot call a tool.
func anthropicToolChoice(raw json.RawMessage, parallel *bool) (map[string]any, bool) {
	parallelDisabled := parallel != nil && !*parallel
	choice := map[string]any{}
	if len(raw) > 0 && strings.TrimSpace(string(raw)) != "null" {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			switch strings.ToLower(strings.TrimSpace(text)) {
			case "none":
				return nil, false
			case "auto":
				choice["type"] = "auto"
			case "required", "any":
				choice["type"] = "any"
			}
		} else {
			var object map[string]any
			if json.Unmarshal(raw, &object) == nil {
				typ, _ := object["type"].(string)
				switch strings.ToLower(strings.TrimSpace(typ)) {
				case "none":
					return nil, false
				case "function":
					function, _ := object["function"].(map[string]any)
					name, _ := function["name"].(string)
					if name = strings.TrimSpace(name); name != "" {
						choice["type"] = "tool"
						choice["name"] = name
					}
				case "tool":
					name, _ := object["name"].(string)
					if name = strings.TrimSpace(name); name != "" {
						choice["type"] = "tool"
						choice["name"] = name
					}
				case "auto", "any":
					choice["type"] = strings.ToLower(typ)
				}
			}
		}
	}
	// Pass-through: omit invents nothing. An explicit parallel_tool_calls=false
	// only rides disable_parallel_tool_use when the client also named a choice;
	// inventing type:"auto" solely to carry that flag is banned.
	if len(choice) == 0 {
		return nil, true
	}
	if parallelDisabled {
		choice["disable_parallel_tool_use"] = true
	}
	return choice, true
}

func messageText(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case []any:
		parts := make([]string, 0, len(value))
		for _, raw := range value {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := part["text"].(string); ok {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func contentBlocks(content any) []any {
	switch value := content.(type) {
	case string:
		return []any{map[string]any{"type": "text", "text": value}}
	case []any:
		blocks := make([]any, 0, len(value))
		for _, raw := range value {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := part["type"].(string)
			if text, ok := part["text"].(string); ok && (typ == "text" || text != "") {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
		}
		if len(blocks) > 0 {
			return blocks
		}
	}
	return []any{map[string]any{"type": "text", "text": ""}}
}

// toolResultContent keeps tool output images inside the tool_result block,
// which is where Anthropic-compatible upstreams expect them. Without this a
// screenshot-returning tool degrades to text only.
func toolResultContent(msg translate.ChatMessage) any {
	text := messageText(msg.Content)
	if len(msg.ToolResultImages) == 0 {
		return text
	}
	blocks := make([]any, 0, len(msg.ToolResultImages)+1)
	if strings.TrimSpace(text) != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	for _, raw := range msg.ToolResultImages {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if block, ok := anthropicImageBlock(part); ok {
			blocks = append(blocks, block)
		}
	}
	if len(blocks) == 0 {
		return text
	}
	return blocks
}

// anthropicImageBlock converts an OpenAI-style image part
// ({"type":"image_url","image_url":{"url":...}}) into an Anthropic image block.
func anthropicImageBlock(part map[string]any) (map[string]any, bool) {
	if blockType, _ := part["type"].(string); blockType == "image" {
		// Already Anthropic-shaped.
		if source, ok := part["source"].(map[string]any); ok {
			return map[string]any{"type": "image", "source": source}, true
		}
		return nil, false
	}
	url := imageURLValue(part["image_url"])
	if url == "" {
		return nil, false
	}
	if mediaType, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,"); ok {
		return map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "base64", "media_type": mediaType, "data": data},
		}, true
	}
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		return map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": url}}, true
	}
	return nil, false
}

func imageURLValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		url, _ := typed["url"].(string)
		return url
	}
	return ""
}

// requestMaxTokens forwards the client's max_tokens verbatim; the upstream
// protocol requires the field, so an absent value falls back to 8192 only
// as a protocol default, never as a catalog maximum.
func requestMaxTokens(req translate.ChatRequest, outputMaximum ...int) int {
	maximum := 0
	if len(outputMaximum) > 0 {
		maximum = outputMaximum[0]
	}
	limit := providers.ResolveMaxOutputTokens(req, maximum, defaultMaxTokens)
	if len(req.MaxTokens) == 0 && len(req.MaxCompletionTokens) == 0 {
		if maximum > 0 {
			policy.LogInvent("minimaxcode", "max_tokens", "catalog_max_output", strconv.Itoa(limit))
		} else {
			policy.LogInvent("minimaxcode", "max_tokens", "protocol_required", strconv.Itoa(defaultMaxTokens))
		}
	}
	return limit
}

func newToolID() string {
	return "toolu_" + randomHex(8)
}
