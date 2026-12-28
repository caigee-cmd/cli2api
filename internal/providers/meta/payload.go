package meta

import (
	"context"
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// buildBody converts ChatRequest into a Meta Muse Responses payload.
func buildBody(ctx context.Context, accountID string, req translate.ChatRequest, caps providers.ModelCapabilities) ([]byte, providers.ResolvedChat, error) {
	obj := map[string]any{
		"model":  req.Model,
		"stream": true,
	}
	input, err := buildInput(req)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	obj["input"] = input

	if len(req.Tools) > 0 {
		var tools []json.RawMessage
		if err := json.Unmarshal(req.Tools, &tools); err == nil && len(tools) > 0 {
			obj["tools"] = normalizeTools(tools)
			// Pass-through: omit tool_choice when the client sent null/empty or
			// a choice that normalizes to nothing (do not invent "" / null /
			// {"type":"function","name":""}).
			if choice, ok := normalizeToolChoice(req.ToolChoice); ok {
				obj["tool_choice"] = choice
			}
			if req.ParallelToolCalls != nil {
				obj["parallel_tool_calls"] = *req.ParallelToolCalls
			}
		}
	}
	if len(req.ResponseFormat) > 0 && string(req.ResponseFormat) != "null" {
		obj["text"] = map[string]any{"format": req.ResponseFormat}
	}
	if limit := providers.ResolveMaxOutputTokens(req, caps.MaxOutput, 0); limit > 0 {
		obj["max_output_tokens"] = limit
	}

	resolved := providers.ResolvedChat{}
	if level := resolveReasoning(req, caps); level != "" {
		obj["reasoning"] = map[string]any{"effort": level}
		resolved.ReasoningLevel = level
	}
	if id := sessionIDFor(ctx, accountID); id != "" {
		obj["prompt_cache_key"] = id
	}

	body, err := json.Marshal(obj)
	if err != nil {
		return nil, providers.ResolvedChat{}, err
	}
	return sanitizeEncryptedContent(body), resolved, nil
}

func resolveReasoning(req translate.ChatRequest, caps providers.ModelCapabilities) string {
	intent := providers.ParseReasoningIntent(req)
	if intent.Disabled {
		if providers.ReasoningOptionIncludes(caps.ReasoningOptions, "none") {
			return "none"
		}
		return ""
	}
	return providers.ResolveReasoningLevel(intent.Level, caps)
}

func buildInput(req translate.ChatRequest) ([]any, error) {
	input := make([]any, 0, len(req.Messages))
	for _, msg := range req.Messages {
		role := msg.Role
		switch role {
		case "system", "developer":
			role = "developer"
		}
		if msg.ToolCallID != "" {
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": msg.ToolCallID,
				"output":  translate.ContentToString(msg.Content),
			})
			continue
		}
		item := map[string]any{
			"type": "message",
			"role": role,
		}
		content, err := responsesContent(msg)
		if err != nil {
			return nil, err
		}
		item["content"] = content
		input = append(input, item)
		if len(msg.ToolCalls) > 0 {
			calls, err := functionCallItems(msg.ToolCalls)
			if err != nil {
				return nil, err
			}
			input = append(input, calls...)
		}
	}
	return input, nil
}

func responsesContent(msg translate.ChatMessage) (any, error) {
	switch content := msg.Content.(type) {
	case string:
		partType := "input_text"
		if msg.Role == "assistant" {
			partType = "output_text"
		}
		return []any{map[string]any{"type": partType, "text": content}}, nil
	case []any:
		parts := make([]any, 0, len(content))
		for _, raw := range content {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := part["type"].(string)
			switch typ {
			case "text":
				partType := "input_text"
				if msg.Role == "assistant" {
					partType = "output_text"
				}
				parts = append(parts, map[string]any{"type": partType, "text": part["text"]})
			case "image_url":
				parts = append(parts, map[string]any{"type": "input_image", "image_url": imageURLString(part["image_url"])})
			default:
				return nil, &providers.Error{Kind: accounts.KindInvalidRequest, Status: 400, Message: "unsupported content type: " + typ}
			}
		}
		return parts, nil
	case nil:
		return []any{}, nil
	default:
		return translate.ContentToString(content), nil
	}
}

func imageURLString(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	if m, ok := value.(map[string]any); ok {
		if u, ok := m["url"].(string); ok {
			return u
		}
	}
	return ""
}

func functionCallItems(raw json.RawMessage) ([]any, error) {
	var calls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil, err
	}
	items := make([]any, 0, len(calls))
	for _, call := range calls {
		args := call.Function.Arguments
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		var argStr string
		if s, ok := rawJSONString(args); ok {
			argStr = s
		} else {
			argStr = string(args)
		}
		items = append(items, map[string]any{
			"type":      "function_call",
			"call_id":   call.ID,
			"name":      call.Function.Name,
			"arguments": argStr,
		})
	}
	return items, nil
}

func normalizeTools(raw []json.RawMessage) []any {
	out := make([]any, 0, len(raw))
	for _, item := range raw {
		var tool map[string]json.RawMessage
		if err := json.Unmarshal(item, &tool); err != nil {
			continue
		}
		typ := rawMapString(tool, "type")
		switch typ {
		case "function":
			var fn map[string]json.RawMessage
			if err := json.Unmarshal(tool["function"], &fn); err != nil {
				continue
			}
			out = append(out, map[string]any{
				"type":        "function",
				"name":        rawMapString(fn, "name"),
				"description": rawMapString(fn, "description"),
				"parameters":  rawMapJSONValue(fn, "parameters"),
			})
		default:
			var passthrough map[string]any
			if json.Unmarshal(item, &passthrough) == nil {
				out = append(out, passthrough)
			}
		}
	}
	return out
}

// normalizeToolChoice maps ChatRequest tool_choice onto Meta Muse Responses
// form. ok is false when the field should be omitted (client omit/null, empty
// string, nameless forced function, or unusable object).
func normalizeToolChoice(raw json.RawMessage) (any, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil, false
		}
		return s, true
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil, false
	}
	switch typ := rawMapString(obj, "type"); typ {
	case "auto", "none", "required":
		return typ, true
	case "function":
		name := ""
		var fn map[string]json.RawMessage
		if json.Unmarshal(obj["function"], &fn) == nil {
			name = rawMapString(fn, "name")
		}
		if name == "" {
			name = rawMapString(obj, "name")
		}
		if name == "" {
			return nil, false
		}
		return map[string]any{"type": "function", "name": name}, true
	default:
		return nil, false
	}
}

func rawMapString(source map[string]json.RawMessage, key string) string {
	var s string
	if json.Unmarshal(source[key], &s) != nil {
		return ""
	}
	return s
}

func rawMapJSONValue(source map[string]json.RawMessage, key string) json.RawMessage {
	value := source[key]
	if len(value) == 0 || string(value) == "null" {
		return nil
	}
	return value
}

func rawJSONString(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}
