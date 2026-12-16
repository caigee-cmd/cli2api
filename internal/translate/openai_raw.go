package translate

import (
	"encoding/json"
	"strings"
)

// RewriteOpenAIChatBody preserves the client's OpenAI chat-completions body and
// changes only the fields the upstream account owns: model and stream. Unknown
// top-level members, message order, and tool/reasoning objects survive.
//
// The developer role is folded into system because several OpenAI-compatible
// upstreams (WorkBuddy, CodeArts) whitelist only system/user/assistant/tool.
// This is an alias conversion, not a content rewrite.
func RewriteOpenAIChatBody(raw []byte, model string, stream bool) ([]byte, error) {
	raw, _ = SanitizeOpenAIChatBody(raw)
	// Keep every top-level member as RawMessage. Decoding the whole envelope
	// into map[string]any would round-trip large integers and provider-private
	// numbers through float64 and silently lose precision. Only messages need a
	// structural repair pass.
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	if model != "" {
		encoded, err := json.Marshal(model)
		if err != nil {
			return nil, err
		}
		envelope["model"] = encoded
	}
	if stream {
		envelope["stream"] = json.RawMessage("true")
	} else {
		// stream_options is only valid on a streaming request; leaving the
		// client's copy in place makes a native non-stream retry fail schema
		// validation at providers that enforce the OpenAI contract.
		envelope["stream"] = json.RawMessage("false")
		delete(envelope, "stream_options")
	}
	if rawMessages, ok := envelope["messages"]; ok && len(rawMessages) > 0 {
		var messages []any
		if err := json.Unmarshal(rawMessages, &messages); err == nil {
			holder := map[string]any{"messages": messages}
			for _, item := range messages {
				message, ok := item.(map[string]any)
				if !ok {
					continue
				}
				role, _ := message["role"].(string)
				if strings.EqualFold(strings.TrimSpace(role), "developer") {
					message["role"] = "system"
				}
			}
			normalizeOpenAIWireBody(holder)
			SanitizeOpenAIWireMessages(holder)
			encoded, err := json.Marshal(holder["messages"])
			if err != nil {
				return nil, err
			}
			envelope["messages"] = encoded
		}
	}
	return json.Marshal(envelope)
}

// normalizeOpenAIWireBody repairs tool-round shapes while preserving every
// unknown member on the messages it keeps. The raw relay cannot reuse the
// struct builder without dropping cache_control, annotations or future fields,
// so this operates on decoded maps and only edits the tool sequence.
//
// Incomplete rounds keep assistant tool_calls and stub empty tool-role
// messages for missing call ids. Converting the round into user prose would
// erase the tool structure the model needs on the next turn.
func normalizeOpenAIWireBody(body map[string]any) {
	messages, ok := body["messages"].([]any)
	if !ok || len(messages) == 0 {
		return
	}
	kept := make([]any, 0, len(messages))
	for i := 0; i < len(messages); {
		message, ok := messages[i].(map[string]any)
		if !ok {
			kept = append(kept, messages[i])
			i++
			continue
		}
		role := openAIWireRole(message)
		if role == "assistant" && len(openAIWireCalls(message)) > 0 {
			calls := openAIWireCalls(message)
			j := i + 1
			results := make([]map[string]any, 0, len(calls))
			for j < len(messages) {
				next, ok := messages[j].(map[string]any)
				if !ok || (openAIWireRole(next) != "tool" && openAIWireRole(next) != "function") {
					break
				}
				results = append(results, next)
				j++
			}
			canonical := canonicalOpenAIWireCalls(calls)
			message["tool_calls"] = canonical
			kept = append(kept, message)
			for _, result := range completeOrStubOpenAIWireResults(canonical, results) {
				kept = append(kept, result)
			}
			i = j
			continue
		}
		if role == "tool" || role == "function" {
			kept = append(kept, openAIWireToolResult(message))
			i++
			continue
		}
		if role == "assistant" && openAIWireContentEmpty(message) {
			i++
			continue
		}
		kept = append(kept, message)
		i++
	}
	body["messages"] = kept
}

// completeOrStubOpenAIWireResults keeps paired tool results and invents empty
// tool-role stubs for call ids that never received a result. Results that do
// not match any call id are dropped rather than rewritten as user prose.
func completeOrStubOpenAIWireResults(canonicalCalls []any, results []map[string]any) []map[string]any {
	callIDs := make([]string, 0, len(canonicalCalls))
	for _, raw := range canonicalCalls {
		call, _ := raw.(map[string]any)
		callIDs = append(callIDs, openAIWireCallID(call))
	}
	byID := make(map[string]map[string]any, len(results))
	for _, result := range results {
		id, _ := result["tool_call_id"].(string)
		if strings.TrimSpace(id) == "" {
			id, _ = result["id"].(string)
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, exists := byID[id]; exists {
			continue
		}
		byID[id] = result
	}
	out := make([]map[string]any, 0, len(callIDs))
	for _, id := range callIDs {
		if id == "" {
			continue
		}
		if result, ok := byID[id]; ok {
			result["role"] = "tool"
			result["tool_call_id"] = id
			out = append(out, result)
			continue
		}
		out = append(out, map[string]any{
			"role":         "tool",
			"tool_call_id": id,
			"content":      "",
		})
	}
	return out
}

func openAIWireRole(message map[string]any) string {
	role, _ := message["role"].(string)
	return strings.ToLower(strings.TrimSpace(role))
}

func openAIWireCalls(message map[string]any) []map[string]any {
	raw, ok := message["tool_calls"].([]any)
	if !ok {
		return nil
	}
	calls := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if call, ok := item.(map[string]any); ok {
			calls = append(calls, call)
		}
	}
	return calls
}

func openAIWireCallID(call map[string]any) string {
	id, _ := call["id"].(string)
	if strings.TrimSpace(id) == "" {
		id, _ = call["tool_call_id"].(string)
	}
	return strings.TrimSpace(id)
}

func completeOpenAIWireRound(calls []map[string]any, results []map[string]any) bool {
	if len(calls) == 0 || len(results) != len(calls) {
		return false
	}
	callIDs := make(map[string]bool, len(calls))
	for _, call := range calls {
		id := openAIWireCallID(call)
		if id == "" || callIDs[id] {
			return false
		}
		callIDs[id] = true
	}
	answered := make(map[string]bool, len(results))
	for _, result := range results {
		id, _ := result["tool_call_id"].(string)
		if id == "" {
			id, _ = result["tool_call_id"].(string)
		}
		if strings.TrimSpace(id) == "" {
			return false
		}
		id = strings.TrimSpace(id)
		if !callIDs[id] || answered[id] {
			return false
		}
		answered[id] = true
	}
	return len(answered) == len(callIDs)
}

func canonicalOpenAIWireCalls(calls []map[string]any) []any {
	out := make([]any, 0, len(calls))
	for _, call := range calls {
		id := openAIWireCallID(call)
		if id == "" {
			id = upstreamNewID("call_")
		}
		name := "tool"
		arguments := "{}"
		if function, ok := call["function"].(map[string]any); ok {
			if value, _ := function["name"].(string); strings.TrimSpace(value) != "" {
				name = value
			}
			switch value := function["arguments"].(type) {
			case string:
				if strings.TrimSpace(value) != "" && json.Valid([]byte(value)) {
					arguments = value
				}
			case map[string]any, []any:
				if encoded, err := json.Marshal(value); err == nil {
					arguments = string(encoded)
				}
			}
		}
		out = append(out, map[string]any{
			"id":   id,
			"type": "function",
			"function": map[string]any{
				"name":      name,
				"arguments": arguments,
			},
		})
	}
	return out
}

func openAIWireCallText(calls []map[string]any) string {
	parts := make([]string, 0, len(calls))
	for _, call := range calls {
		name := "tool"
		if function, ok := call["function"].(map[string]any); ok {
			if value, _ := function["name"].(string); strings.TrimSpace(value) != "" {
				name = value
			}
		}
		id := openAIWireCallID(call)
		if id == "" {
			parts = append(parts, name)
			continue
		}
		parts = append(parts, name+"("+id+")")
	}
	return "[tool calls]\n" + strings.Join(parts, ", ")
}

func openAIWireContentEmpty(message map[string]any) bool {
	if _, ok := message["tool_calls"]; ok {
		return false
	}
	if _, ok := message["tool_result_images"]; ok {
		return false
	}
	if reasoning, _ := message["reasoning_content"].(string); strings.TrimSpace(reasoning) != "" {
		return false
	}
	switch content := message["content"].(type) {
	case []any:
		return len(content) == 0
	case string:
		return strings.TrimSpace(content) == ""
	default:
		return content == nil
	}
}

func openAIWireText(content any) string {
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

func openAIWireToolResult(message map[string]any) map[string]any {
	text := strings.TrimSpace(openAIWireText(message["content"]))
	if text == "" {
		text = "(no output)"
	}
	if images, ok := message["tool_result_images"].([]any); ok && len(images) > 0 {
		markers := make([]string, 0, len(images))
		for _, image := range images {
			part, _ := image.(map[string]any)
			url := upstreamImageURLValue(part["image_url"])
			if url == "" {
				markers = append(markers, "[tool returned an image]")
			} else {
				markers = append(markers, "[tool returned image: "+url+"]")
			}
		}
		text += "\n" + strings.Join(markers, "\n")
	}
	id, _ := message["tool_call_id"].(string)
	if strings.TrimSpace(id) == "" {
		id, _ = message["name"].(string)
	}
	marker := "[tool result]"
	if strings.TrimSpace(id) != "" {
		marker = "[tool result " + strings.TrimSpace(id) + "]"
	}
	return map[string]any{"role": "user", "content": marker + "\n" + text}
}
