package translate

import (
	"encoding/json"
	"fmt"
	"strings"
)

// SanitizeOpenAIChatBody rewrites declared function names in an OpenAI chat
// body before a native adapter relays it. It is the raw-body twin of
// SanitizeChatToolNames: the gateway already sanitizes the parsed ChatRequest,
// but a native relay must not bypass that protection. When no name changes it
// returns the original body and nil, so byte-identical pass-through remains the
// common case.
func SanitizeOpenAIChatBody(raw json.RawMessage) (json.RawMessage, map[string]string) {
	if len(raw) == 0 {
		return raw, nil
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil {
		return raw, nil
	}
	tools, _ := body["tools"]
	choice, _ := body["tool_choice"]
	var messages []ChatMessage
	if rawMessages, ok := body["messages"]; ok && len(rawMessages) > 0 {
		_ = json.Unmarshal(rawMessages, &messages)
	}
	probe := ChatRequest{Tools: tools, ToolChoice: choice, Messages: messages}
	reverse := SanitizeChatToolNames(&probe)
	if len(reverse) == 0 {
		return raw, nil
	}
	rewrite := inverseToolNames(reverse)
	if len(tools) > 0 {
		body["tools"] = rewriteRawToolArray(tools, rewrite)
	}
	if len(choice) > 0 {
		body["tool_choice"] = rewriteToolChoiceValue(choice, rewrite)
	}
	if messages, ok := body["messages"]; ok && len(messages) > 0 {
		if rewritten := rewriteRawToolCallMessages(messages, rewrite); string(rewritten) != string(messages) {
			body["messages"] = rewritten
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return raw, nil
	}
	return encoded, reverse
}

// RewriteAnthropicMessagesBody keeps the client's Anthropic Messages body and
// replaces only the routing model and stream flag. Tool declarations and
// historical tool_use names are rewritten to the same portable alphabet the
// translated path uses, so a native relay cannot reintroduce a name the
// upstream rejects. It returns the safe-name -> original map for the response
// relay.
func RewriteAnthropicMessagesBody(raw json.RawMessage, model string, stream bool) (json.RawMessage, map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil, fmt.Errorf("anthropic body required")
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, nil, fmt.Errorf("anthropic body must be a JSON object: %w", err)
	}
	if strings.TrimSpace(model) != "" {
		body["model"] = mustJSONString(strings.TrimSpace(model))
	}
	if stream {
		body["stream"] = json.RawMessage("true")
	} else {
		body["stream"] = json.RawMessage("false")
	}
	reverse := sanitizeAnthropicToolNames(body)
	if len(reverse) > 0 {
		rewrite := inverseToolNames(reverse)
		if tools, ok := body["tools"]; ok && len(tools) > 0 {
			body["tools"] = rewriteRawToolArray(tools, rewrite)
		}
		if choice, ok := body["tool_choice"]; ok && len(choice) > 0 {
			body["tool_choice"] = rewriteAnthropicToolChoice(choice, rewrite)
		}
		if messages, ok := body["messages"]; ok && len(messages) > 0 {
			body["messages"] = rewriteAnthropicContentToolNames(messages, rewrite)
		}
	}
	if messages, ok := body["messages"]; ok && len(messages) > 0 {
		body["messages"] = normalizeAnthropicRawMessages(messages)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	return encoded, reverse, nil
}

func normalizeAnthropicRawMessages(raw json.RawMessage) json.RawMessage {
	var messages []any
	if json.Unmarshal(raw, &messages) != nil {
		return raw
	}
	for i := 0; i < len(messages); i++ {
		message, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		role, _ := message["role"].(string)
		role = strings.ToLower(strings.TrimSpace(role))
		if role != "assistant" {
			continue
		}
		content, _ := message["content"].([]any)
		callIDs := anthropicToolUseIDs(content)
		if len(callIDs) == 0 {
			continue
		}
		var nextResults map[string]bool
		if i+1 < len(messages) {
			next, _ := messages[i+1].(map[string]any)
			if next != nil && strings.EqualFold(strings.TrimSpace(asString(next["role"])), "user") {
				nextContent, _ := next["content"].([]any)
				nextResults = anthropicToolResultIDs(nextContent)
			}
		}
		if anthropicRoundComplete(callIDs, nextResults) {
			continue
		}
		replaced := make([]any, 0, len(content))
		for _, rawBlock := range content {
			block, ok := rawBlock.(map[string]any)
			if !ok || block["type"] != "tool_use" {
				replaced = append(replaced, rawBlock)
				continue
			}
			id := asString(block["id"])
			name := asString(block["name"])
			replaced = append(replaced, anthropicBlockAsText(block, "[tool call "+name+"("+id+")]"))
		}
		message["content"] = replaced
	}
	// A user tool_result is only valid immediately after the assistant turn that
	// declared its tool_use id. Orphaned results (the usual residue of a stopped
	// stream) become text so the rest of the conversation still reaches the model.
	for i := 0; i < len(messages); i++ {
		message, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(asString(message["role"])))
		if role != "user" {
			continue
		}
		content, _ := message["content"].([]any)
		if len(content) == 0 {
			continue
		}
		var previousCalls map[string]bool
		if i > 0 {
			previous, _ := messages[i-1].(map[string]any)
			if previous != nil && strings.EqualFold(strings.TrimSpace(asString(previous["role"])), "assistant") {
				previousContent, _ := previous["content"].([]any)
				previousCalls = anthropicToolUseIDs(previousContent)
			}
		}
		replaced := make([]any, 0, len(content))
		for _, rawBlock := range content {
			block, ok := rawBlock.(map[string]any)
			if !ok || block["type"] != "tool_result" {
				replaced = append(replaced, rawBlock)
				continue
			}
			id := asString(block["tool_use_id"])
			if previousCalls[id] {
				replaced = append(replaced, rawBlock)
				continue
			}
			replaced = append(replaced, anthropicBlockAsText(block, "[tool result "+id+"]"))
		}
		message["content"] = replaced
	}
	if len(messages) > 0 {
		if first, _ := messages[0].(map[string]any); first != nil && strings.EqualFold(strings.TrimSpace(asString(first["role"])), "assistant") {
			messages = append([]any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "..."}}}}, messages...)
		}
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return raw
	}
	return encoded
}

func asString(value any) string {
	text, _ := value.(string)
	return text
}

func anthropicToolUseIDs(content []any) map[string]bool {
	ids := make(map[string]bool)
	for _, rawBlock := range content {
		block, ok := rawBlock.(map[string]any)
		if !ok || block["type"] != "tool_use" {
			continue
		}
		if id := strings.TrimSpace(asString(block["id"])); id != "" {
			ids[id] = true
		}
	}
	return ids
}

func anthropicToolResultIDs(content []any) map[string]bool {
	ids := make(map[string]bool)
	for _, rawBlock := range content {
		block, ok := rawBlock.(map[string]any)
		if !ok || block["type"] != "tool_result" {
			continue
		}
		if id := strings.TrimSpace(asString(block["tool_use_id"])); id != "" {
			ids[id] = true
		}
	}
	return ids
}

func anthropicRoundComplete(calls, results map[string]bool) bool {
	if len(calls) == 0 || len(results) != len(calls) {
		return false
	}
	for id := range calls {
		if !results[id] {
			return false
		}
	}
	return true
}

func anthropicBlockAsText(block map[string]any, marker string) map[string]any {
	text := marker
	if output := anthropicBlockText(block["content"]); strings.TrimSpace(output) != "" {
		text += "\n" + output
	}
	out := make(map[string]any, len(block))
	for key, value := range block {
		out[key] = value
	}
	out["type"] = "text"
	out["text"] = text
	delete(out, "id")
	delete(out, "name")
	delete(out, "input")
	delete(out, "tool_use_id")
	delete(out, "content")
	delete(out, "is_error")
	return out
}

func anthropicBlockText(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case []any:
		parts := make([]string, 0, len(value))
		for _, raw := range value {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := block["text"].(string); ok {
				parts = append(parts, text)
				continue
			}
			if blockType, _ := block["type"].(string); blockType == "image" || blockType == "document" {
				parts = append(parts, "["+blockType+"]")
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}

func inverseToolNames(reverse map[string]string) func(string) string {
	byOriginal := make(map[string]string, len(reverse))
	for safe, original := range reverse {
		byOriginal[original] = safe
	}
	return func(name string) string {
		if safe, ok := byOriginal[strings.TrimSpace(name)]; ok {
			return safe
		}
		return name
	}
}

func rewriteRawToolArray(raw json.RawMessage, rewrite func(string) string) json.RawMessage {
	var tools []json.RawMessage
	if json.Unmarshal(raw, &tools) != nil {
		return raw
	}
	out := make([]json.RawMessage, 0, len(tools))
	for _, tool := range tools {
		out = append(out, rewriteToolObject(tool, rewrite))
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return encoded
}

func rewriteRawToolCallMessages(raw json.RawMessage, rewrite func(string) string) json.RawMessage {
	var messages []json.RawMessage
	if json.Unmarshal(raw, &messages) != nil {
		return raw
	}
	out := make([]json.RawMessage, 0, len(messages))
	for _, message := range messages {
		var object map[string]json.RawMessage
		if json.Unmarshal(message, &object) != nil {
			out = append(out, message)
			continue
		}
		if calls, ok := object["tool_calls"]; ok && len(calls) > 0 {
			object["tool_calls"] = rewriteRawToolCallArray(calls, rewrite)
		}
		if role := strings.ToLower(strings.TrimSpace(rawMapString(object, "role"))); role == "tool" || role == "function" {
			if name := rawMapString(object, "name"); name != "" {
				object["name"] = mustJSONString(rewrite(name))
			}
		}
		encoded, err := json.Marshal(object)
		if err != nil {
			out = append(out, message)
			continue
		}
		out = append(out, encoded)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return encoded
}

func rewriteRawToolCallArray(raw json.RawMessage, rewrite func(string) string) json.RawMessage {
	var calls []json.RawMessage
	if json.Unmarshal(raw, &calls) != nil {
		return raw
	}
	out := make([]json.RawMessage, 0, len(calls))
	for _, call := range calls {
		var object map[string]json.RawMessage
		if json.Unmarshal(call, &object) != nil {
			out = append(out, call)
			continue
		}
		if fnRaw, ok := object["function"]; ok {
			var function map[string]json.RawMessage
			if json.Unmarshal(fnRaw, &function) == nil {
				if name := rawMapString(function, "name"); name != "" {
					function["name"] = mustJSONString(rewrite(name))
					if encoded, err := json.Marshal(function); err == nil {
						object["function"] = encoded
					}
				}
			}
		}
		encoded, err := json.Marshal(object)
		if err != nil {
			out = append(out, call)
			continue
		}
		out = append(out, encoded)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return encoded
}

func sanitizeAnthropicToolNames(body map[string]json.RawMessage) map[string]string {
	used := map[string]string{}
	reverse := map[string]string{}
	rewrite := func(name string) string {
		original := strings.TrimSpace(name)
		if original == "" {
			return name
		}
		safe := uniqueToolName(original, used)
		if safe != original {
			reverse[safe] = original
		}
		return safe
	}
	if tools, ok := body["tools"]; ok && len(tools) > 0 {
		var items []json.RawMessage
		if json.Unmarshal(tools, &items) == nil {
			for _, item := range items {
				rewriteToolObject(item, rewrite)
			}
		}
	}
	// A resumed Claude conversation can carry tool_use history without the
	// matching declaration. Those names still have to fit the upstream
	// alphabet, so collect them even when body["tools"] is absent.
	if messages, ok := body["messages"]; ok && len(messages) > 0 {
		var items []json.RawMessage
		if json.Unmarshal(messages, &items) == nil {
			for _, item := range items {
				var message map[string]json.RawMessage
				if json.Unmarshal(item, &message) != nil {
					continue
				}
				content, ok := message["content"]
				if !ok || len(content) == 0 {
					continue
				}
				var blocks []json.RawMessage
				if json.Unmarshal(content, &blocks) != nil {
					continue
				}
				for _, block := range blocks {
					var object map[string]json.RawMessage
					if json.Unmarshal(block, &object) != nil {
						continue
					}
					if strings.EqualFold(strings.TrimSpace(rawMapString(object, "type")), "tool_use") {
						if name := rawMapString(object, "name"); name != "" {
							rewrite(name)
						}
					}
				}
			}
		}
	}
	if len(reverse) == 0 {
		return nil
	}
	return reverse
}

func rewriteAnthropicToolChoice(raw json.RawMessage, rewrite func(string) string) json.RawMessage {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return raw
	}
	if name := rawMapString(object, "name"); name != "" {
		object["name"] = mustJSONString(rewrite(name))
	}
	encoded, err := json.Marshal(object)
	if err != nil {
		return raw
	}
	return encoded
}

func rewriteAnthropicContentToolNames(raw json.RawMessage, rewrite func(string) string) json.RawMessage {
	var messages []json.RawMessage
	if json.Unmarshal(raw, &messages) != nil {
		return raw
	}
	out := make([]json.RawMessage, 0, len(messages))
	for _, message := range messages {
		var object map[string]json.RawMessage
		if json.Unmarshal(message, &object) != nil {
			out = append(out, message)
			continue
		}
		if content, ok := object["content"]; ok && len(content) > 0 {
			var blocks []json.RawMessage
			if json.Unmarshal(content, &blocks) == nil {
				for i, block := range blocks {
					var blockObject map[string]json.RawMessage
					if json.Unmarshal(block, &blockObject) != nil {
						continue
					}
					if blocksType := strings.ToLower(strings.TrimSpace(rawMapString(blockObject, "type"))); blocksType == "tool_use" || blocksType == "tool_result" {
						if name := rawMapString(blockObject, "name"); name != "" {
							blockObject["name"] = mustJSONString(rewrite(name))
						}
					}
					encoded, err := json.Marshal(blockObject)
					if err == nil {
						blocks[i] = encoded
					}
				}
				if encoded, err := json.Marshal(blocks); err == nil {
					object["content"] = encoded
				}
			}
		}
		encoded, err := json.Marshal(object)
		if err != nil {
			out = append(out, message)
			continue
		}
		out = append(out, encoded)
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return encoded
}

// RestoreAnthropicMessageToolNames maps portable tool names back to the names
// the client declared on a non-streaming Anthropic message body. It preserves
// every unknown member and only rewrites string values under a "name" key.
func RestoreAnthropicMessageToolNames(raw json.RawMessage, names map[string]string) json.RawMessage {
	if len(raw) == 0 || len(names) == 0 {
		return raw
	}
	var message any
	if json.Unmarshal(raw, &message) != nil {
		return raw
	}
	restoreToolNamesInValue(message, names)
	encoded, err := json.Marshal(message)
	if err != nil {
		return raw
	}
	return encoded
}

func restoreToolNamesInValue(value any, names map[string]string) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if key == "name" {
				if text, ok := child.(string); ok {
					typed[key] = RestoreToolCallName(text, names)
					continue
				}
			}
			restoreToolNamesInValue(child, names)
		}
	case []any:
		for _, child := range typed {
			restoreToolNamesInValue(child, names)
		}
	}
}
