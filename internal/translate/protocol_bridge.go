package translate

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	corestream "github.com/caigee-cmd/cli2api/internal/core/stream"
)

// ProtocolCapabilityError is a field-level, fail-closed conversion error. It is
// returned when a protocol hop would silently drop or reinterpret an important
// member. The gateway maps it onto the public unsupported-capability contract.
type ProtocolCapabilityError struct {
	Field      string
	Capability string
	Message    string
}

func (e *ProtocolCapabilityError) Error() string {
	if e == nil {
		return ""
	}
	capability := strings.TrimSpace(e.Capability)
	if capability == "" {
		capability = "requested_protocol"
	}
	if strings.TrimSpace(e.Field) != "" {
		if strings.TrimSpace(e.Message) != "" {
			return fmt.Sprintf("field %q cannot be converted to %s: %s", e.Field, capability, e.Message)
		}
		return fmt.Sprintf("field %q cannot be converted to %s without loss", e.Field, capability)
	}
	if strings.TrimSpace(e.Message) != "" {
		return fmt.Sprintf("cannot convert to %s: %s", capability, e.Message)
	}
	return fmt.Sprintf("cannot convert to %s without loss", capability)
}

func protocolFieldError(field, capability, format string, args ...any) error {
	return &ProtocolCapabilityError{
		Field:      strings.TrimSpace(field),
		Capability: strings.TrimSpace(capability),
		Message:    fmt.Sprintf(format, args...),
	}
}

var protocolSessionAliasKeys = map[string]struct{}{
	"session_id": {}, "sessionId": {}, "session-id": {},
	"prompt_cache_key": {}, "promptCacheKey": {},
	"conversation_id": {}, "conversationId": {}, "conversation-id": {},
	"thread_id": {}, "threadId": {}, "task_id": {}, "taskId": {},
	"chat_id": {}, "chatId": {}, "session": {},
	"meta": {}, "context": {},
}

func decodeProtocolObject(raw []byte, capability string) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, protocolFieldError("body", capability, "request body must be a JSON object")
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil, protocolFieldError("body", capability, "invalid JSON: %v", err)
	}
	if fields == nil {
		return nil, protocolFieldError("body", capability, "request body must be a JSON object")
	}
	return fields, nil
}

func checkProtocolFields(fields map[string]json.RawMessage, capability string, allowed map[string]struct{}, ignored map[string]struct{}) error {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, ok := allowed[key]; ok {
			continue
		}
		if _, ok := ignored[key]; ok {
			continue
		}
		if isJSONNull(fields[key]) {
			continue
		}
		return protocolFieldError(key, capability, "field is not supported by the %s protocol", capability)
	}
	return nil
}

func protocolObject(raw json.RawMessage, field, capability string) (map[string]json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || jsonKind(raw) != '{' {
		return nil, protocolFieldError(field, capability, "must be a JSON object")
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, protocolFieldError(field, capability, "must be a JSON object")
	}
	return out, nil
}

func protocolArray(raw json.RawMessage, field, capability string) ([]json.RawMessage, error) {
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, protocolFieldError(field, capability, "must be an array")
	}
	return out, nil
}

func protocolString(raw json.RawMessage, field, capability string) (string, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", protocolFieldError(field, capability, "must be a string")
	}
	return value, nil
}

func protocolBool(raw json.RawMessage, field, capability string) (bool, error) {
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, protocolFieldError(field, capability, "must be a boolean")
	}
	return value, nil
}

func protocolPositiveInt(raw json.RawMessage, field, capability string) error {
	var value int64
	if err := json.Unmarshal(raw, &value); err != nil || value <= 0 {
		return protocolFieldError(field, capability, "must be a positive integer")
	}
	return nil
}

// AnthropicMessagesToResponsesRequest converts an Anthropic Messages request
// directly into an OpenAI Responses request. It never traverses ChatRequest, so
// fields such as tool_use/tool_result identity and content block ordering do
// not suffer a second semantic loss. Any important field without an exact
// Responses representation is rejected with a field-level capability error.
func AnthropicMessagesToResponsesRequest(raw []byte, model string) ([]byte, error) {
	const target = "responses"
	fields, err := decodeProtocolObject(raw, target)
	if err != nil {
		return nil, err
	}
	allowed := map[string]struct{}{
		"model": {}, "messages": {}, "system": {}, "max_tokens": {}, "stream": {},
		"tools": {}, "tool_choice": {}, "thinking": {}, "temperature": {}, "top_p": {},
		"top_k": {}, "stop_sequences": {}, "output_config": {}, "metadata": {}, "service_tier": {},
		"conversation": {},
	}
	if err := checkProtocolFields(fields, target, allowed, protocolSessionAliasKeys); err != nil {
		return nil, err
	}
	rawModel, _ := rawJSONString(fields["model"])
	if strings.TrimSpace(model) == "" {
		model = strings.TrimSpace(rawModel)
	}
	if strings.TrimSpace(model) == "" {
		return nil, protocolFieldError("model", target, "model required")
	}
	if raw, ok := fields["max_tokens"]; !ok || isJSONNull(raw) {
		return nil, protocolFieldError("max_tokens", target, "max_tokens is required to map to max_output_tokens")
	} else if err := protocolPositiveInt(raw, "max_tokens", target); err != nil {
		return nil, err
	}
	for _, field := range []string{"thinking", "output_config"} {
		if raw, ok := fields[field]; ok && !isJSONNull(raw) && !emptyJSON(raw) {
			return nil, protocolFieldError(field, target, "Anthropic %s has no lossless Responses representation", field)
		}
	}
	if raw, ok := fields["top_k"]; ok && !isJSONNull(raw) {
		return nil, protocolFieldError("top_k", target, "Responses has no top_k control")
	}
	if raw, ok := fields["stop_sequences"]; ok && !isJSONNull(raw) && !emptyJSON(raw) {
		return nil, protocolFieldError("stop_sequences", target, "Responses has no stop_sequences control")
	}

	out := map[string]any{
		"model":             strings.TrimSpace(model),
		"max_output_tokens": json.RawMessage(bytes.TrimSpace(fields["max_tokens"])),
	}
	if raw, ok := fields["stream"]; ok && !isJSONNull(raw) {
		stream, err := protocolBool(raw, "stream", target)
		if err != nil {
			return nil, err
		}
		out["stream"] = stream
	}
	for _, field := range []string{"temperature", "top_p", "service_tier"} {
		if raw, ok := fields[field]; ok && !isJSONNull(raw) {
			out[field] = json.RawMessage(append([]byte(nil), raw...))
		}
	}
	if raw, ok := fields["system"]; ok && !isJSONNull(raw) {
		instructions, err := anthropicSystemToResponses(raw, target)
		if err != nil {
			return nil, err
		}
		if instructions != "" {
			out["instructions"] = instructions
		}
	}
	messagesRaw, ok := fields["messages"]
	if !ok || isJSONNull(messagesRaw) {
		return nil, protocolFieldError("messages", target, "messages required")
	}
	messages, err := protocolArray(messagesRaw, "messages", target)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, protocolFieldError("messages", target, "messages must not be empty")
	}
	items := make([]any, 0, len(messages))
	for i, rawMessage := range messages {
		converted, err := anthropicMessageToResponsesItems(rawMessage, i, target)
		if err != nil {
			return nil, err
		}
		items = append(items, converted...)
	}
	if len(items) == 0 {
		return nil, protocolFieldError("messages", target, "messages produced no Responses input items")
	}
	out["input"] = items
	if raw, ok := fields["tools"]; ok && !isJSONNull(raw) {
		tools, err := anthropicToolsToResponses(raw, target)
		if err != nil {
			return nil, err
		}
		if len(tools) > 0 {
			out["tools"] = tools
		}
	}
	if raw, ok := fields["tool_choice"]; ok && !isJSONNull(raw) {
		choice, parallel, err := anthropicToolChoiceToResponses(raw, target)
		if err != nil {
			return nil, err
		}
		if choice != nil {
			out["tool_choice"] = choice
		}
		if parallel != nil {
			out["parallel_tool_calls"] = *parallel
		}
	}
	if raw, ok := fields["metadata"]; ok && !isJSONNull(raw) {
		metadata, err := protocolStringMap(raw, "metadata", target)
		if err != nil {
			return nil, err
		}
		if len(metadata) > 0 {
			out["metadata"] = metadata
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if _, err := ParseNativeResponses(encoded); err != nil {
		return nil, protocolFieldError("body", target, "converted request is invalid: %v", err)
	}
	return encoded, nil
}

func anthropicSystemToResponses(raw json.RawMessage, target string) (string, error) {
	if text, ok := rawJSONString(raw); ok {
		return text, nil
	}
	blocks, err := protocolArray(raw, "system", target)
	if err != nil {
		return "", err
	}
	texts := make([]string, 0, len(blocks))
	for i, blockRaw := range blocks {
		field := fmt.Sprintf("system[%d]", i)
		block, err := protocolObject(blockRaw, field, target)
		if err != nil {
			return "", err
		}
		if err := checkProtocolFields(block, target, map[string]struct{}{"type": {}, "text": {}}, nil); err != nil {
			return "", protocolFieldError(field+"."+errorField(err), target, "%s", errorMessage(err))
		}
		if rawMapString(block, "type") != "text" {
			return "", protocolFieldError(field+".type", target, "only text system blocks can be converted")
		}
		text, err := protocolString(block["text"], field+".text", target)
		if err != nil {
			return "", err
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n"), nil
}
func anthropicMessageToResponsesItems(raw json.RawMessage, index int, target string) ([]any, error) {
	field := fmt.Sprintf("messages[%d]", index)
	message, err := protocolObject(raw, field, target)
	if err != nil {
		return nil, err
	}
	if err := checkProtocolFields(message, target, map[string]struct{}{"role": {}, "content": {}}, nil); err != nil {
		return nil, protocolFieldError(field+"."+errorField(err), target, "%s", errorMessage(err))
	}
	role := strings.ToLower(strings.TrimSpace(rawMapString(message, "role")))
	if role != "user" && role != "assistant" {
		return nil, protocolFieldError(field+".role", target, "role %q cannot be converted losslessly; use user or assistant", role)
	}
	contentRaw, ok := message["content"]
	if !ok || isJSONNull(contentRaw) {
		return nil, protocolFieldError(field+".content", target, "content required")
	}
	if text, ok := rawJSONString(contentRaw); ok {
		partType := "input_text"
		if role == "assistant" {
			partType = "output_text"
		}
		return []any{map[string]any{
			"type": "message", "role": role,
			"content": []any{map[string]any{"type": partType, "text": text}},
		}}, nil
	}
	blocks, err := protocolArray(contentRaw, field+".content", target)
	if err != nil {
		return nil, err
	}
	items := make([]any, 0, len(blocks))
	pendingParts := make([]any, 0)
	flushMessage := func() {
		if len(pendingParts) == 0 {
			return
		}
		items = append(items, map[string]any{"type": "message", "role": role, "content": pendingParts})
		pendingParts = nil
	}
	for blockIndex, blockRaw := range blocks {
		blockField := fmt.Sprintf("%s.content[%d]", field, blockIndex)
		block, err := protocolObject(blockRaw, blockField, target)
		if err != nil {
			return nil, err
		}
		blockType := rawMapString(block, "type")
		switch blockType {
		case "text":
			if err := checkProtocolFields(block, target, map[string]struct{}{"type": {}, "text": {}}, nil); err != nil {
				return nil, protocolFieldError(blockField+"."+errorField(err), target, "%s", errorMessage(err))
			}
			text, err := protocolString(block["text"], blockField+".text", target)
			if err != nil {
				return nil, err
			}
			partType := "input_text"
			if role == "assistant" {
				partType = "output_text"
			}
			pendingParts = append(pendingParts, map[string]any{"type": partType, "text": text})
		case "image":
			imageURL, err := anthropicImageURL(block, blockField, target)
			if err != nil {
				return nil, err
			}
			pendingParts = append(pendingParts, map[string]any{"type": "input_image", "image_url": imageURL})
		case "tool_use":
			if role != "assistant" {
				return nil, protocolFieldError(blockField+".type", target, "tool_use is only valid in an assistant message")
			}
			if err := checkProtocolFields(block, target, map[string]struct{}{"type": {}, "id": {}, "name": {}, "input": {}}, nil); err != nil {
				return nil, protocolFieldError(blockField+"."+errorField(err), target, "%s", errorMessage(err))
			}
			callID := rawMapString(block, "id")
			name := rawMapString(block, "name")
			if callID == "" || name == "" {
				return nil, protocolFieldError(blockField, target, "tool_use requires id and name")
			}
			arguments := rawMapJSON(block, "input")
			if len(arguments) == 0 || string(arguments) == "null" {
				arguments = json.RawMessage(`{}`)
			}
			if !json.Valid(arguments) {
				return nil, protocolFieldError(blockField+".input", target, "tool_use.input must be valid JSON")
			}
			flushMessage()
			items = append(items, map[string]any{
				"type": "function_call", "call_id": callID, "name": name, "arguments": string(arguments),
			})
		case "tool_result":
			if role != "user" {
				return nil, protocolFieldError(blockField+".type", target, "tool_result is only valid in a user message")
			}
			if err := checkProtocolFields(block, target, map[string]struct{}{"type": {}, "tool_use_id": {}, "content": {}}, nil); err != nil {
				return nil, protocolFieldError(blockField+"."+errorField(err), target, "%s", errorMessage(err))
			}
			if raw, ok := block["is_error"]; ok && !isJSONNull(raw) {
				return nil, protocolFieldError(blockField+".is_error", target, "Responses function_call_output has no is_error member")
			}
			callID := rawMapString(block, "tool_use_id")
			if callID == "" {
				return nil, protocolFieldError(blockField+".tool_use_id", target, "tool_use_id required")
			}
			output, err := anthropicToolResultToResponsesOutput(rawMapJSON(block, "content"), blockField+".content", target)
			if err != nil {
				return nil, err
			}
			flushMessage()
			items = append(items, map[string]any{"type": "function_call_output", "call_id": callID, "output": output})
		case "thinking", "redacted_thinking":
			return nil, protocolFieldError(blockField+".type", target, "signed Anthropic thinking cannot be represented losslessly in Responses")
		case "document":
			return nil, protocolFieldError(blockField+".type", target, "Anthropic document blocks have no lossless Responses input representation")
		case "server_tool_use", "mcp_tool_use", "web_search_tool_result", "web_fetch_tool_result", "code_execution_tool_result", "mcp_tool_result":
			return nil, protocolFieldError(blockField+".type", target, "server-side tool block %q has no lossless Responses representation", blockType)
		case "audio", "input_audio", "video", "video_url":
			return nil, protocolFieldError(blockField+".type", blockType, "media capability %q is not supported", blockType)
		default:
			return nil, protocolFieldError(blockField+".type", target, "unsupported content block %q", blockType)
		}
	}
	flushMessage()
	return items, nil
}

func anthropicImageURL(block map[string]json.RawMessage, field, target string) (string, error) {
	sourceRaw, ok := block["source"]
	if !ok || isJSONNull(sourceRaw) {
		return "", protocolFieldError(field+".source", target, "image source required")
	}
	source, err := protocolObject(sourceRaw, field+".source", target)
	if err != nil {
		return "", err
	}
	switch rawMapString(source, "type") {
	case "url":
		url := rawMapString(source, "url")
		if url == "" {
			return "", protocolFieldError(field+".source.url", target, "image URL required")
		}
		return url, nil
	case "base64":
		mediaType := rawMapString(source, "media_type")
		data := rawMapString(source, "data")
		if mediaType == "" || data == "" {
			return "", protocolFieldError(field+".source", target, "base64 image requires media_type and data")
		}
		return "data:" + mediaType + ";base64," + data, nil
	default:
		return "", protocolFieldError(field+".source.type", target, "unsupported image source type")
	}
}

func anthropicToolResultToResponsesOutput(raw json.RawMessage, field, target string) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return "", nil
	}
	if text, ok := rawJSONString(raw); ok {
		return text, nil
	}
	blocks, err := protocolArray(raw, field, target)
	if err != nil {
		return nil, err
	}
	parts := make([]any, 0, len(blocks))
	for i, blockRaw := range blocks {
		blockField := fmt.Sprintf("%s[%d]", field, i)
		block, err := protocolObject(blockRaw, blockField, target)
		if err != nil {
			return nil, err
		}
		switch rawMapString(block, "type") {
		case "text":
			text, err := protocolString(block["text"], blockField+".text", target)
			if err != nil {
				return nil, err
			}
			parts = append(parts, map[string]any{"type": "input_text", "text": text})
		case "image":
			url, err := anthropicImageURL(block, blockField, target)
			if err != nil {
				return nil, err
			}
			parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
		default:
			return nil, protocolFieldError(blockField+".type", target, "tool_result content block %q cannot be converted", rawMapString(block, "type"))
		}
	}
	return parts, nil
}

func anthropicToolsToResponses(raw json.RawMessage, target string) ([]any, error) {
	tools, err := protocolArray(raw, "tools", target)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(tools))
	for i, toolRaw := range tools {
		field := fmt.Sprintf("tools[%d]", i)
		tool, err := protocolObject(toolRaw, field, target)
		if err != nil {
			return nil, err
		}
		if err := checkProtocolFields(tool, target, map[string]struct{}{"type": {}, "name": {}, "description": {}, "input_schema": {}, "strict": {}}, nil); err != nil {
			return nil, protocolFieldError(field+"."+errorField(err), target, "%s", errorMessage(err))
		}
		if typ := rawMapString(tool, "type"); typ != "" && typ != "custom" {
			return nil, protocolFieldError(field+".type", target, "Anthropic tool type %q has no lossless Responses representation", typ)
		}
		name := rawMapString(tool, "name")
		if name == "" {
			return nil, protocolFieldError(field+".name", target, "tool name required")
		}
		if raw, ok := tool["strict"]; ok && !isJSONNull(raw) {
			return nil, protocolFieldError(field+".strict", target, "Anthropic strict tools cannot be mapped to Responses function tools")
		}
		item := map[string]any{"type": "function", "name": name}
		if desc := rawMapString(tool, "description"); desc != "" {
			item["description"] = desc
		}
		if params, ok := tool["input_schema"]; ok && !isJSONNull(params) {
			if jsonKind(params) != '{' {
				return nil, protocolFieldError(field+".input_schema", target, "must be a JSON object")
			}
			item["parameters"] = json.RawMessage(append([]byte(nil), params...))
		}
		out = append(out, item)
	}
	return out, nil
}

func anthropicToolChoiceToResponses(raw json.RawMessage, target string) (any, *bool, error) {
	choice, err := protocolObject(raw, "tool_choice", target)
	if err != nil {
		return nil, nil, err
	}
	if err := checkProtocolFields(choice, target, map[string]struct{}{"type": {}, "name": {}, "disable_parallel_tool_use": {}}, nil); err != nil {
		return nil, nil, protocolFieldError("tool_choice."+errorField(err), target, "%s", errorMessage(err))
	}
	var parallel *bool
	if value, ok := choice["disable_parallel_tool_use"]; ok && !isJSONNull(value) {
		disable, err := protocolBool(value, "tool_choice.disable_parallel_tool_use", target)
		if err != nil {
			return nil, nil, err
		}
		allow := !disable
		parallel = &allow
	}
	switch rawMapString(choice, "type") {
	case "auto":
		return "auto", parallel, nil
	case "any":
		return "required", parallel, nil
	case "none":
		return "none", parallel, nil
	case "tool":
		name := rawMapString(choice, "name")
		if name == "" {
			return nil, nil, protocolFieldError("tool_choice.name", target, "tool choice name required")
		}
		return map[string]any{"type": "function", "name": name}, parallel, nil
	default:
		return nil, nil, protocolFieldError("tool_choice.type", target, "unsupported Anthropic tool choice type")
	}
}

// ResponsesToAnthropicMessagesRequest converts a Responses request directly to
// Anthropic Messages without passing through ChatRequest. Stateful Responses
// members (previous_response_id/conversation) must be resolved by the gateway
// before this conversion and are rejected here if still present.
func ResponsesToAnthropicMessagesRequest(raw []byte, model string) ([]byte, error) {
	const target = "anthropic_messages"
	fields, err := decodeProtocolObject(raw, target)
	if err != nil {
		return nil, err
	}
	allowed := map[string]struct{}{
		"model": {}, "input": {}, "instructions": {}, "max_output_tokens": {}, "stream": {},
		"tools": {}, "tool_choice": {}, "temperature": {}, "top_p": {}, "parallel_tool_calls": {},
		"metadata": {},
	}
	if err := checkProtocolFields(fields, target, allowed, protocolSessionAliasKeys); err != nil {
		return nil, err
	}
	for _, field := range []string{"previous_response_id", "conversation", "reasoning", "text", "store", "include", "truncation", "service_tier", "prompt_cache_key", "safety_identifier", "user", "background", "max_tool_calls", "top_logprobs", "presence_penalty", "frequency_penalty"} {
		if raw, ok := fields[field]; ok && !isJSONNull(raw) && !emptyJSON(raw) {
			return nil, protocolFieldError(field, target, "Responses %s has no lossless Anthropic Messages representation", field)
		}
	}
	rawModel, _ := rawJSONString(fields["model"])
	if strings.TrimSpace(model) == "" {
		model = strings.TrimSpace(rawModel)
	}
	if strings.TrimSpace(model) == "" {
		return nil, protocolFieldError("model", target, "model required")
	}
	maxTokensRaw := fields["max_output_tokens"]
	if len(maxTokensRaw) == 0 || isJSONNull(maxTokensRaw) {
		return nil, protocolFieldError("max_output_tokens", target, "max_output_tokens is required for Anthropic max_tokens")
	}
	if err := protocolPositiveInt(maxTokensRaw, "max_output_tokens", target); err != nil {
		return nil, err
	}
	out := map[string]any{
		"model":      strings.TrimSpace(model),
		"max_tokens": json.RawMessage(bytes.TrimSpace(maxTokensRaw)),
	}
	if raw, ok := fields["stream"]; ok && !isJSONNull(raw) {
		stream, err := protocolBool(raw, "stream", target)
		if err != nil {
			return nil, err
		}
		out["stream"] = stream
	}
	for _, field := range []string{"temperature", "top_p"} {
		if raw, ok := fields[field]; ok && !isJSONNull(raw) {
			out[field] = json.RawMessage(append([]byte(nil), raw...))
		}
	}
	var systemBlocks []any
	if raw, ok := fields["instructions"]; ok && !isJSONNull(raw) {
		blocks, err := responsesInstructionsToAnthropic(raw, target)
		if err != nil {
			return nil, err
		}
		systemBlocks = append(systemBlocks, blocks...)
	}
	inputRaw, ok := fields["input"]
	if !ok || isJSONNull(inputRaw) {
		return nil, protocolFieldError("input", target, "input required")
	}
	messages := make([]map[string]any, 0)
	if text, ok := rawJSONString(inputRaw); ok {
		messages = appendAnthropicMessage(messages, "user", []any{map[string]any{"type": "text", "text": text}})
	} else {
		items, err := protocolArray(inputRaw, "input", target)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, protocolFieldError("input", target, "input must not be empty")
		}
		for i, itemRaw := range items {
			field := fmt.Sprintf("input[%d]", i)
			item, err := protocolObject(itemRaw, field, target)
			if err != nil {
				return nil, err
			}
			itemType := rawMapString(item, "type")
			if itemType == "" && rawMapString(item, "role") != "" {
				itemType = "message"
			}
			switch itemType {
			case "message":
				role := strings.ToLower(strings.TrimSpace(rawMapString(item, "role")))
				if role == "system" || role == "developer" {
					blocks, err := responsesContentToAnthropicTextBlocks(rawMapJSON(item, "content"), field+".content", target)
					if err != nil {
						return nil, err
					}
					systemBlocks = append(systemBlocks, blocks...)
					continue
				}
				if role != "user" && role != "assistant" {
					return nil, protocolFieldError(field+".role", target, "role %q cannot be converted losslessly", role)
				}
				blocks, err := responsesContentToAnthropicBlocks(rawMapJSON(item, "content"), role, field+".content", target)
				if err != nil {
					return nil, err
				}
				if len(blocks) > 0 {
					messages = appendAnthropicMessage(messages, role, blocks)
				}
			case "function_call":
				callID := rawMapString(item, "call_id")
				if callID == "" {
					callID = rawMapString(item, "id")
				}
				name := rawMapString(item, "name")
				if callID == "" || name == "" {
					return nil, protocolFieldError(field, target, "function_call requires call_id and name")
				}
				argsRaw := rawMapJSON(item, "arguments")
				input := json.RawMessage(`{}`)
				if len(argsRaw) > 0 && string(argsRaw) != "null" {
					var argsText string
					if err := json.Unmarshal(argsRaw, &argsText); err == nil {
						if strings.TrimSpace(argsText) != "" {
							if !json.Valid([]byte(argsText)) {
								return nil, protocolFieldError(field+".arguments", target, "function_call arguments must be valid JSON")
							}
							input = json.RawMessage(argsText)
						}
					} else if json.Valid(argsRaw) {
						input = argsRaw
					} else {
						return nil, protocolFieldError(field+".arguments", target, "function_call arguments must be a JSON string")
					}
				}
				messages = appendAnthropicMessage(messages, "assistant", []any{map[string]any{
					"type": "tool_use", "id": callID, "name": name, "input": input,
				}})
			case "function_call_output":
				callID := rawMapString(item, "call_id")
				if callID == "" {
					return nil, protocolFieldError(field+".call_id", target, "function_call_output requires call_id")
				}
				content, err := responsesOutputToAnthropicToolResult(rawMapJSON(item, "output"), field+".output", target)
				if err != nil {
					return nil, err
				}
				messages = appendAnthropicMessage(messages, "user", []any{map[string]any{
					"type": "tool_result", "tool_use_id": callID, "content": content,
				}})
			case "reasoning", "item_reference":
				return nil, protocolFieldError(field+".type", target, "Responses %s item has no lossless Anthropic Messages representation", itemType)
			case "input_audio", "audio", "video", "video_url":
				return nil, protocolFieldError(field+".type", itemType, "media capability %q is not supported", itemType)
			default:
				return nil, protocolFieldError(field+".type", target, "unsupported Responses input item %q", itemType)
			}
		}
	}
	if len(systemBlocks) > 0 {
		out["system"] = systemBlocks
	}
	if len(messages) == 0 {
		return nil, protocolFieldError("input", target, "input produced no Anthropic messages")
	}
	out["messages"] = messages
	if raw, ok := fields["tools"]; ok && !isJSONNull(raw) {
		tools, err := responsesToolsToAnthropic(raw, target)
		if err != nil {
			return nil, err
		}
		if len(tools) > 0 {
			out["tools"] = tools
		}
	}
	if raw, ok := fields["tool_choice"]; ok && !isJSONNull(raw) {
		choice, err := responsesToolChoiceToAnthropic(raw, target)
		if err != nil {
			return nil, err
		}
		if choice != nil {
			out["tool_choice"] = choice
		}
	}
	if raw, ok := fields["parallel_tool_calls"]; ok && !isJSONNull(raw) {
		parallel, err := protocolBool(raw, "parallel_tool_calls", target)
		if err != nil {
			return nil, err
		}
		choice, _ := out["tool_choice"].(map[string]any)
		if choice == nil {
			choice = map[string]any{"type": "auto"}
		}
		choice["disable_parallel_tool_use"] = !parallel
		out["tool_choice"] = choice
	}
	if raw, ok := fields["metadata"]; ok && !isJSONNull(raw) {
		meta, err := protocolStringMap(raw, "metadata", target)
		if err != nil {
			return nil, err
		}
		if len(meta) > 0 {
			if len(meta) != 1 || strings.TrimSpace(meta["user_id"]) == "" {
				return nil, protocolFieldError("metadata", target, "Anthropic metadata only supports user_id")
			}
			out["metadata"] = map[string]any{"user_id": meta["user_id"]}
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	if _, err := ParseMessagesEnvelope(encoded); err != nil {
		return nil, protocolFieldError("body", target, "converted request is invalid: %v", err)
	}
	return encoded, nil
}

func responsesInstructionsToAnthropic(raw json.RawMessage, target string) ([]any, error) {
	if text, ok := rawJSONString(raw); ok {
		return []any{map[string]any{"type": "text", "text": text}}, nil
	}
	blocks, err := protocolArray(raw, "instructions", target)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(blocks))
	for i, blockRaw := range blocks {
		field := fmt.Sprintf("instructions[%d]", i)
		block, err := protocolObject(blockRaw, field, target)
		if err != nil {
			return nil, err
		}
		if err := checkProtocolFields(block, target, map[string]struct{}{"type": {}, "text": {}}, nil); err != nil {
			return nil, protocolFieldError(field+"."+errorField(err), target, "%s", errorMessage(err))
		}
		switch rawMapString(block, "type") {
		case "input_text", "output_text", "text":
			text, err := protocolString(block["text"], field+".text", target)
			if err != nil {
				return nil, err
			}
			out = append(out, map[string]any{"type": "text", "text": text})
		default:
			return nil, protocolFieldError(field+".type", target, "instruction block %q cannot be converted", rawMapString(block, "type"))
		}
	}
	return out, nil
}

func responsesContentToAnthropicTextBlocks(raw json.RawMessage, field, target string) ([]any, error) {
	blocks, err := responsesContentToAnthropicBlocks(raw, "user", field, target)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(blocks))
	for i, block := range blocks {
		m, ok := block.(map[string]any)
		if !ok || m["type"] != "text" {
			return nil, protocolFieldError(fmt.Sprintf("%s[%d]", field, i), target, "system/developer content must be text")
		}
		out = append(out, m)
	}
	return out, nil
}

func responsesContentToAnthropicBlocks(raw json.RawMessage, role, field, target string) ([]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return nil, protocolFieldError(field, target, "content required")
	}
	if text, ok := rawJSONString(raw); ok {
		return []any{map[string]any{"type": "text", "text": text}}, nil
	}
	parts, err := protocolArray(raw, field, target)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(parts))
	for i, partRaw := range parts {
		partField := fmt.Sprintf("%s[%d]", field, i)
		part, err := protocolObject(partRaw, partField, target)
		if err != nil {
			return nil, err
		}
		switch rawMapString(part, "type") {
		case "input_text", "output_text", "text":
			text, err := protocolString(part["text"], partField+".text", target)
			if err != nil {
				return nil, err
			}
			out = append(out, map[string]any{"type": "text", "text": text})
		case "input_image", "image_url":
			url := rawMapString(part, "image_url")
			if url == "" {
				if nested, ok := part["image_url"]; ok {
					if obj, err := protocolObject(nested, partField+".image_url", target); err == nil {
						url = rawMapString(obj, "url")
					}
				}
			}
			if url == "" {
				return nil, protocolFieldError(partField+".image_url", target, "image URL required")
			}
			source := map[string]any{"type": "url", "url": url}
			if strings.HasPrefix(url, "data:") {
				mediaType, data, ok := splitDataURL(url)
				if !ok {
					return nil, protocolFieldError(partField+".image_url", target, "invalid data URL")
				}
				source = map[string]any{"type": "base64", "media_type": mediaType, "data": data}
			}
			out = append(out, map[string]any{"type": "image", "source": source})
		case "input_file", "file":
			return nil, protocolFieldError(partField+".type", target, "Responses file input has no lossless Anthropic conversion")
		case "input_audio", "audio", "audio_url", "video", "video_url":
			return nil, protocolFieldError(partField+".type", rawMapString(part, "type"), "media capability %q is not supported", rawMapString(part, "type"))
		case "refusal":
			return nil, protocolFieldError(partField+".type", target, "Responses refusal content cannot be converted losslessly")
		default:
			return nil, protocolFieldError(partField+".type", target, "unsupported Responses content part %q", rawMapString(part, "type"))
		}
	}
	return out, nil
}

func responsesOutputToAnthropicToolResult(raw json.RawMessage, field, target string) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return "", nil
	}
	if text, ok := rawJSONString(raw); ok {
		return text, nil
	}
	parts, err := responsesContentToAnthropicBlocks(raw, "user", field, target)
	if err != nil {
		return nil, err
	}
	return parts, nil
}

func appendAnthropicMessage(messages []map[string]any, role string, blocks []any) []map[string]any {
	if len(blocks) == 0 {
		return messages
	}
	if len(messages) > 0 {
		last := messages[len(messages)-1]
		if lastRole, _ := last["role"].(string); lastRole == role {
			existing, _ := last["content"].([]any)
			last["content"] = append(existing, blocks...)
			return messages
		}
	}
	return append(messages, map[string]any{"role": role, "content": blocks})
}
func responsesToolsToAnthropic(raw json.RawMessage, target string) ([]any, error) {
	tools, err := protocolArray(raw, "tools", target)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(tools))
	for i, toolRaw := range tools {
		field := fmt.Sprintf("tools[%d]", i)
		tool, err := protocolObject(toolRaw, field, target)
		if err != nil {
			return nil, err
		}
		if err := checkProtocolFields(tool, target, map[string]struct{}{"type": {}, "name": {}, "description": {}, "parameters": {}, "strict": {}}, nil); err != nil {
			return nil, protocolFieldError(field+"."+errorField(err), target, "%s", errorMessage(err))
		}
		if typ := rawMapString(tool, "type"); typ != "function" {
			return nil, protocolFieldError(field+".type", target, "Responses tool type %q has no lossless Anthropic representation", typ)
		}
		if raw, ok := tool["strict"]; ok && !isJSONNull(raw) {
			return nil, protocolFieldError(field+".strict", target, "Responses strict tools cannot be mapped to Anthropic tools")
		}
		name := rawMapString(tool, "name")
		if name == "" {
			return nil, protocolFieldError(field+".name", target, "tool name required")
		}
		params, ok := tool["parameters"]
		if !ok || isJSONNull(params) || jsonKind(params) != '{' {
			return nil, protocolFieldError(field+".parameters", target, "Anthropic tools require an object input_schema")
		}
		item := map[string]any{"name": name, "input_schema": json.RawMessage(append([]byte(nil), params...))}
		if desc := rawMapString(tool, "description"); desc != "" {
			item["description"] = desc
		}
		out = append(out, item)
	}
	return out, nil
}

func responsesToolChoiceToAnthropic(raw json.RawMessage, target string) (any, error) {
	if text, ok := rawJSONString(raw); ok {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "auto":
			return map[string]any{"type": "auto"}, nil
		case "none":
			return map[string]any{"type": "none"}, nil
		case "required":
			return map[string]any{"type": "any"}, nil
		default:
			return nil, protocolFieldError("tool_choice", target, "unsupported tool choice %q", text)
		}
	}
	choice, err := protocolObject(raw, "tool_choice", target)
	if err != nil {
		return nil, err
	}
	if err := checkProtocolFields(choice, target, map[string]struct{}{"type": {}, "name": {}}, nil); err != nil {
		return nil, protocolFieldError("tool_choice."+errorField(err), target, "%s", errorMessage(err))
	}
	if rawMapString(choice, "type") != "function" {
		return nil, protocolFieldError("tool_choice.type", target, "only function tool choices can be converted")
	}
	name := rawMapString(choice, "name")
	if name == "" {
		return nil, protocolFieldError("tool_choice.name", target, "tool choice name required")
	}
	return map[string]any{"type": "tool", "name": name}, nil
}

func protocolStringMap(raw json.RawMessage, field, capability string) (map[string]string, error) {
	if len(bytes.TrimSpace(raw)) == 0 || jsonKind(raw) != '{' {
		return nil, protocolFieldError(field, capability, "must be an object of strings")
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, protocolFieldError(field, capability, "must be an object of strings")
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		text, err := protocolString(value, field+"."+key, capability)
		if err != nil {
			return nil, err
		}
		out[key] = text
	}
	return out, nil
}

func splitDataURL(raw string) (mediaType, data string, ok bool) {
	if !strings.HasPrefix(raw, "data:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(raw, "data:")
	comma := strings.IndexByte(rest, ',')
	if comma <= 0 {
		return "", "", false
	}
	header, payload := rest[:comma], rest[comma+1:]
	if !strings.HasSuffix(header, ";base64") {
		return "", "", false
	}
	mediaType = strings.TrimSuffix(header, ";base64")
	if mediaType == "" || payload == "" {
		return "", "", false
	}
	return mediaType, payload, true
}

func errorField(err error) string {
	var capabilityErr *ProtocolCapabilityError
	if ok := asProtocolCapabilityError(err, &capabilityErr); ok {
		return capabilityErr.Field
	}
	return "field"
}

func errorMessage(err error) string {
	var capabilityErr *ProtocolCapabilityError
	if ok := asProtocolCapabilityError(err, &capabilityErr); ok && capabilityErr.Message != "" {
		return capabilityErr.Message
	}
	if err == nil {
		return ""
	}
	return err.Error()
}

func asProtocolCapabilityError(err error, target **ProtocolCapabilityError) bool {
	if err == nil {
		return false
	}
	if value, ok := err.(*ProtocolCapabilityError); ok {
		*target = value
		return true
	}
	return false
}

// ResponsesResponseToAnthropicMessage converts a non-streaming Responses object
// to an Anthropic message directly. Signed reasoning items are rejected rather
// than silently stripped.
func ResponsesResponseToAnthropicMessage(raw []byte, model, requestID string) (json.RawMessage, error) {
	const target = "anthropic_messages"
	fields, err := decodeProtocolObject(raw, target)
	if err != nil {
		return nil, err
	}
	status := strings.ToLower(strings.TrimSpace(rawMapString(fields, "status")))
	if status == "failed" || status == "cancelled" {
		return nil, protocolFieldError("status", target, "Responses response status %q cannot be converted to a successful Anthropic message", status)
	}
	output, err := protocolArray(fields["output"], "output", target)
	if err != nil {
		return nil, err
	}
	blocks := make([]any, 0)
	hasToolUse := false
	hasRefusal := false
	for i, itemRaw := range output {
		field := fmt.Sprintf("output[%d]", i)
		item, err := protocolObject(itemRaw, field, target)
		if err != nil {
			return nil, err
		}
		switch rawMapString(item, "type") {
		case "message":
			content, err := protocolArray(item["content"], field+".content", target)
			if err != nil {
				return nil, err
			}
			for j, partRaw := range content {
				partField := fmt.Sprintf("%s.content[%d]", field, j)
				part, err := protocolObject(partRaw, partField, target)
				if err != nil {
					return nil, err
				}
				switch rawMapString(part, "type") {
				case "output_text", "text":
					text, err := protocolString(part["text"], partField+".text", target)
					if err != nil {
						return nil, err
					}
					blocks = append(blocks, map[string]any{"type": "text", "text": text})
				case "refusal":
					text, err := protocolString(part["refusal"], partField+".refusal", target)
					if err != nil {
						return nil, err
					}
					blocks = append(blocks, map[string]any{"type": "text", "text": text})
					hasRefusal = true
				default:
					return nil, protocolFieldError(partField+".type", target, "unsupported Responses output content %q", rawMapString(part, "type"))
				}
			}
		case "function_call":
			callID := rawMapString(item, "call_id")
			if callID == "" {
				callID = rawMapString(item, "id")
			}
			name := rawMapString(item, "name")
			if callID == "" || name == "" {
				return nil, protocolFieldError(field, target, "function_call requires call_id and name")
			}
			argsRaw := rawMapJSON(item, "arguments")
			input := json.RawMessage(`{}`)
			if len(argsRaw) > 0 && string(argsRaw) != "null" {
				var text string
				if err := json.Unmarshal(argsRaw, &text); err == nil {
					if strings.TrimSpace(text) != "" {
						if !json.Valid([]byte(text)) {
							return nil, protocolFieldError(field+".arguments", target, "function_call arguments must be valid JSON")
						}
						input = json.RawMessage(text)
					}
				} else if json.Valid(argsRaw) {
					input = argsRaw
				} else {
					return nil, protocolFieldError(field+".arguments", target, "function_call arguments must be a JSON string")
				}
			}
			blocks = append(blocks, map[string]any{"type": "tool_use", "id": callID, "name": name, "input": input})
			hasToolUse = true
		case "reasoning":
			return nil, protocolFieldError(field+".type", target, "Responses reasoning items cannot be represented losslessly in Anthropic Messages")
		default:
			return nil, protocolFieldError(field+".type", target, "unsupported Responses output item %q", rawMapString(item, "type"))
		}
	}
	stopReason := "end_turn"
	if hasRefusal {
		stopReason = "refusal"
	}
	if hasToolUse {
		stopReason = "tool_use"
	} else if status == "incomplete" {
		if details, err := protocolObject(fields["incomplete_details"], "incomplete_details", target); err == nil {
			switch rawMapString(details, "reason") {
			case "max_output_tokens":
				stopReason = "max_tokens"
			case "content_filter":
				stopReason = "refusal"
			}
		}
	}
	id := rawMapString(fields, "id")
	if id == "" {
		id = "msg_" + strings.TrimSpace(requestID)
	} else if strings.HasPrefix(id, "resp_") {
		id = "msg_" + strings.TrimPrefix(id, "resp_")
	}
	responseModel := firstNonEmptyString(rawMapString(fields, "model"), model)
	usage := anthropicUsageFromResponses(fields["usage"], target)
	out := map[string]any{
		"id": id, "type": "message", "role": "assistant", "model": responseModel,
		"content": blocks, "stop_reason": stopReason, "stop_sequence": nil, "usage": usage,
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

// AnthropicMessageToResponsesResponse converts a non-streaming Anthropic
// message to a Responses object directly, preserving tool_use identity and
// usage accounting. Thinking/redacted_thinking blocks are rejected because
// their signatures have no lossless Responses equivalent.
func AnthropicMessageToResponsesResponse(raw []byte, model, requestID string) (json.RawMessage, error) {
	const target = "responses"
	fields, err := decodeProtocolObject(raw, target)
	if err != nil {
		return nil, err
	}
	content, err := protocolArray(fields["content"], "content", target)
	if err != nil {
		return nil, err
	}
	output := make([]any, 0)
	for i, blockRaw := range content {
		field := fmt.Sprintf("content[%d]", i)
		block, err := protocolObject(blockRaw, field, target)
		if err != nil {
			return nil, err
		}
		switch rawMapString(block, "type") {
		case "text":
			text, err := protocolString(block["text"], field+".text", target)
			if err != nil {
				return nil, err
			}
			if len(output) > 0 {
				if last, ok := output[len(output)-1].(map[string]any); ok && last["type"] == "message" {
					parts, _ := last["content"].([]any)
					last["content"] = append(parts, map[string]any{"type": "output_text", "text": text, "annotations": []any{}})
					continue
				}
			}
			output = append(output, map[string]any{
				"id":   "msg_" + firstNonEmptyString(strings.TrimPrefix(rawMapString(fields, "id"), "msg_"), requestID),
				"type": "message", "status": "completed", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
			})
		case "tool_use":
			callID := rawMapString(block, "id")
			name := rawMapString(block, "name")
			if callID == "" || name == "" {
				return nil, protocolFieldError(field, target, "tool_use requires id and name")
			}
			args := rawMapJSON(block, "input")
			if len(args) == 0 || string(args) == "null" {
				args = json.RawMessage(`{}`)
			}
			if !json.Valid(args) {
				return nil, protocolFieldError(field+".input", target, "tool_use.input must be valid JSON")
			}
			output = append(output, map[string]any{
				"id": "fc_" + callID, "type": "function_call", "status": "completed",
				"call_id": callID, "name": name, "arguments": string(args),
			})
		case "thinking", "redacted_thinking":
			return nil, protocolFieldError(field+".type", target, "Anthropic thinking signatures cannot be represented losslessly in Responses")
		default:
			return nil, protocolFieldError(field+".type", target, "unsupported Anthropic content block %q", rawMapString(block, "type"))
		}
	}
	stopReason := strings.ToLower(strings.TrimSpace(rawMapString(fields, "stop_reason")))
	status := "completed"
	var incomplete any
	switch stopReason {
	case "max_tokens":
		status = "incomplete"
		incomplete = map[string]any{"reason": "max_output_tokens"}
	case "refusal":
		status = "incomplete"
		incomplete = map[string]any{"reason": "content_filter"}
	}
	id := rawMapString(fields, "id")
	if id == "" {
		id = "resp_" + strings.TrimSpace(requestID)
	} else if strings.HasPrefix(id, "msg_") {
		id = "resp_" + strings.TrimPrefix(id, "msg_")
	}
	responseModel := firstNonEmptyString(rawMapString(fields, "model"), model)
	usage := responsesUsageFromAnthropic(fields["usage"], target)
	out := map[string]any{
		"id": id, "object": "response", "created_at": time.Now().Unix(), "status": status,
		"model": responseModel, "output": output, "usage": usage,
	}
	if incomplete != nil {
		out["incomplete_details"] = incomplete
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func anthropicUsageFromResponses(raw json.RawMessage, target string) map[string]any {
	usage := map[string]any{"input_tokens": 0, "output_tokens": 0}
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return usage
	}
	obj, err := protocolObject(raw, "usage", target)
	if err != nil {
		return usage
	}
	var input, output int
	_ = json.Unmarshal(obj["input_tokens"], &input)
	_ = json.Unmarshal(obj["output_tokens"], &output)
	usage["input_tokens"] = input
	usage["output_tokens"] = output
	if detailsRaw, ok := obj["input_tokens_details"]; ok && !isJSONNull(detailsRaw) {
		if details, err := protocolObject(detailsRaw, "usage.input_tokens_details", target); err == nil {
			if raw, ok := details["cached_tokens"]; ok && !isJSONNull(raw) {
				var value int
				if json.Unmarshal(raw, &value) == nil {
					usage["cache_read_input_tokens"] = value
				}
			}
			if raw, ok := details["cache_write_tokens"]; ok && !isJSONNull(raw) {
				var value int
				if json.Unmarshal(raw, &value) == nil {
					usage["cache_creation_input_tokens"] = value
				}
			}
		}
	}
	return usage
}

func responsesUsageFromAnthropic(raw json.RawMessage, target string) map[string]any {
	usage := map[string]any{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}
	if len(bytes.TrimSpace(raw)) == 0 || isJSONNull(raw) {
		return usage
	}
	obj, err := protocolObject(raw, "usage", target)
	if err != nil {
		return usage
	}
	var input, output, cacheRead, cacheWrite int
	_ = json.Unmarshal(obj["input_tokens"], &input)
	_ = json.Unmarshal(obj["output_tokens"], &output)
	_ = json.Unmarshal(obj["cache_read_input_tokens"], &cacheRead)
	_ = json.Unmarshal(obj["cache_creation_input_tokens"], &cacheWrite)
	usage["input_tokens"] = input
	usage["output_tokens"] = output
	usage["total_tokens"] = input + output
	details := map[string]any{}
	if cacheRead > 0 {
		details["cached_tokens"] = cacheRead
	}
	if cacheWrite > 0 {
		details["cache_write_tokens"] = cacheWrite
	}
	if len(details) > 0 {
		usage["input_tokens_details"] = details
	}
	return usage
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// CollectAnthropicMessages reconstructs a non-streaming Anthropic message from
// an upstream Messages SSE stream. It is used only when an adapter implements
// the streaming native slot but not its non-streaming companion.
func CollectAnthropicMessages(body io.Reader) (json.RawMessage, error) {
	type blockState struct {
		blockType string
		text      strings.Builder
		partial   strings.Builder
		id        string
		name      string
		signature strings.Builder
	}
	blocks := map[int]*blockState{}
	var message map[string]any
	var stopReason string
	var stopSequence any
	usage := map[string]any{}
	sawStop := false
	err := readSSEFrames(body, func(_, data string) error {
		if strings.TrimSpace(data) == "" || strings.TrimSpace(data) == "[DONE]" {
			return nil
		}
		var event map[string]json.RawMessage
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return err
		}
		eventType := rawMapString(event, "type")
		switch eventType {
		case "message_start":
			if err := json.Unmarshal(event["message"], &message); err != nil {
				return err
			}
		case "content_block_start":
			index := rawInt(event["index"])
			var block map[string]json.RawMessage
			if err := json.Unmarshal(event["content_block"], &block); err != nil {
				return err
			}
			state := &blockState{blockType: rawMapString(block, "type"), id: rawMapString(block, "id"), name: rawMapString(block, "name")}
			if state.blockType == "text" {
				state.text.WriteString(rawMapContentString(block, "text"))
			}
			if state.blockType == "thinking" {
				state.text.WriteString(rawMapContentString(block, "thinking"))
				state.signature.WriteString(rawMapString(block, "signature"))
			}
			blocks[index] = state
		case "content_block_delta":
			index := rawInt(event["index"])
			state := blocks[index]
			if state == nil {
				return fmt.Errorf("anthropic stream delta for unknown block %d", index)
			}
			var delta map[string]json.RawMessage
			if err := json.Unmarshal(event["delta"], &delta); err != nil {
				return err
			}
			switch rawMapString(delta, "type") {
			case "text_delta":
				state.text.WriteString(rawMapContentString(delta, "text"))
			case "input_json_delta":
				state.partial.WriteString(rawMapContentString(delta, "partial_json"))
			case "thinking_delta":
				state.text.WriteString(rawMapContentString(delta, "thinking"))
			case "signature_delta":
				state.signature.WriteString(rawMapContentString(delta, "signature"))
			}
		case "message_delta":
			if raw, ok := event["delta"]; ok {
				var delta map[string]json.RawMessage
				if json.Unmarshal(raw, &delta) == nil {
					stopReason = rawMapString(delta, "stop_reason")
					if seq, ok := delta["stop_sequence"]; ok {
						stopSequence = json.RawMessage(append([]byte(nil), seq...))
					}
				}
			}
			if raw, ok := event["usage"]; ok {
				var deltaUsage map[string]any
				if json.Unmarshal(raw, &deltaUsage) == nil {
					for key, value := range deltaUsage {
						usage[key] = value
					}
				}
			}
		case "message_stop":
			sawStop = true
		case "error":
			return fmt.Errorf("anthropic stream error: %s", string(event["error"]))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !sawStop || message == nil {
		return nil, fmt.Errorf("anthropic stream ended before message_stop")
	}
	indexes := make([]int, 0, len(blocks))
	for index := range blocks {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	content := make([]any, 0, len(indexes))
	for _, index := range indexes {
		state := blocks[index]
		switch state.blockType {
		case "text":
			content = append(content, map[string]any{"type": "text", "text": state.text.String()})
		case "tool_use":
			input := json.RawMessage(`{}`)
			if text := strings.TrimSpace(state.partial.String()); text != "" {
				if !json.Valid([]byte(text)) {
					return nil, fmt.Errorf("anthropic tool_use %q has invalid streamed JSON", state.name)
				}
				input = json.RawMessage(text)
			}
			content = append(content, map[string]any{"type": "tool_use", "id": state.id, "name": state.name, "input": input})
		case "thinking":
			block := map[string]any{"type": "thinking", "thinking": state.text.String()}
			if state.signature.Len() > 0 {
				block["signature"] = state.signature.String()
			}
			content = append(content, block)
		case "redacted_thinking":
			content = append(content, map[string]any{"type": "redacted_thinking", "data": state.text.String()})
		}
	}
	if existing, ok := message["usage"].(map[string]any); ok {
		for key, value := range usage {
			existing[key] = value
		}
		usage = existing
	}
	message["content"] = content
	if stopReason != "" {
		message["stop_reason"] = stopReason
	}
	if stopSequence != nil {
		message["stop_sequence"] = stopSequence
	}
	if len(usage) > 0 {
		message["usage"] = usage
	}
	encoded, err := json.Marshal(message)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func rawInt(raw json.RawMessage) int {
	var value int
	_ = json.Unmarshal(raw, &value)
	return value
}

func readSSEFrames(src io.Reader, handle func(event, data string) error) error {
	if src == nil {
		return io.EOF
	}
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	lines := make([]string, 0, 4)
	flush := func() error {
		if len(lines) == 0 {
			return nil
		}
		eventName, data := corestream.ParseFrame(lines)
		lines = lines[:0]
		if strings.TrimSpace(data) == "" && (eventName == "" || eventName == "message") {
			return nil
		}
		return handle(eventName, data)
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return flush()
}
