package trae

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// PrepareBody rewrites an OpenAI chat body into Trae llm_utils_chat form.
// fn is the chat scene; empty falls back to Function.
func PrepareBody(src []byte, fn string) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	obj["stream"] = true
	if fn == "" {
		fn = Function
	}
	obj["function"] = fn

	if msgs, ok := obj["messages"].([]any); ok {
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

	model, _ := obj["model"].(string)
	model = strings.TrimSpace(model)
	if model == "" {
		model = DefaultModel
	}
	obj["config_name"] = model
	obj["model"] = model

	normalizeToolChoice(obj)
	normalizeTools(obj)
	// Trae CN rejects 0-9 available_tool_list entries with 403 access_rejected
	// [U002]. Real tools use the client_ prefix; pad to 16 with placeholders.
	obj["available_tool_list"] = availableToolList(obj["tools"])
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

func normalizeToolChoice(obj map[string]any) {
	suppress := func() {
		delete(obj, "tools")
		delete(obj, "functions")
	}
	tc, present := obj["tool_choice"]
	if !present {
		return
	}
	switch v := tc.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), "none") {
			delete(obj, "tool_choice")
			suppress()
		}
	case map[string]any:
		typ, _ := v["type"].(string)
		typ = strings.ToLower(strings.TrimSpace(typ))
		switch typ {
		case "none":
			delete(obj, "tool_choice")
			suppress()
		case "auto", "required":
			obj["tool_choice"] = typ
		case "function":
			name := ""
			if fn, ok := v["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
			}
			if name == "" {
				name, _ = v["name"].(string)
			}
			if name = strings.TrimSpace(name); name != "" {
				obj["tool_choice"] = name
			} else {
				obj["tool_choice"] = "auto"
			}
		default:
			delete(obj, "tool_choice")
		}
	default:
		delete(obj, "tool_choice")
	}
}

func normalizeTools(obj map[string]any) {
	raw, present := obj["tools"]
	if !present {
		return
	}
	if raw == nil {
		delete(obj, "tools")
		return
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	normalized, err := translate.NormalizeOpenAITools(encoded)
	if err != nil || len(normalized) == 0 {
		delete(obj, "tools")
		delete(obj, "tool_choice")
		return
	}
	var list []any
	if err := json.Unmarshal(normalized, &list); err != nil {
		return
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			continue
		}
		if params, ok := fn["parameters"]; ok {
			switch typed := params.(type) {
			case map[string]any:
				if s, err := json.Marshal(typed); err == nil {
					fn["parameters"] = string(s)
				}
			case string:
				if hardened := translate.HardenToolSchema(json.RawMessage(typed)); len(hardened) > 0 {
					fn["parameters"] = string(hardened)
				}
			}
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		delete(obj, "tools")
		delete(obj, "tool_choice")
		return
	}
	obj["tools"] = out
}

const (
	availableToolSlots = 16
	toolSlotPrefix     = "__trae_client_tool_slot_"
	clientToolPrefix   = "client_"
)

// availableToolList builds the name list Trae CN counts before accepting a
// chat. Real tools are written as client_<name>; the list is always at least
// 16 entries, padded with __trae_client_tool_slot_<index>.
func availableToolList(raw any) []string {
	names := make([]string, 0, availableToolSlots)
	seen := map[string]struct{}{}
	if list, ok := raw.([]any); ok {
		for _, item := range list {
			tool, ok := item.(map[string]any)
			if !ok {
				continue
			}
			fn, _ := tool["function"].(map[string]any)
			name, _ := fn["name"].(string)
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			label := clientToolPrefix + name
			if _, dup := seen[label]; dup {
				continue
			}
			seen[label] = struct{}{}
			names = append(names, label)
		}
	}
	length := availableToolSlots
	if len(names) > length {
		length = len(names)
	}
	out := make([]string, length)
	for i := 0; i < length; i++ {
		if i < len(names) {
			out[i] = names[i]
			continue
		}
		out[i] = fmt.Sprintf("%s%d", toolSlotPrefix, i)
	}
	return out
}

// isPlaceholderTool reports a padded slot name that must not be relayed as a
// client tool call.
func isPlaceholderTool(name string) bool {
	return strings.HasPrefix(strings.TrimSpace(name), toolSlotPrefix)
}
