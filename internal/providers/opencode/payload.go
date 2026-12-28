package opencode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"

	"strconv"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// buildPayload renders the request for the selected protocol. ceiling is the
// model's declared context window, or 0 when the catalog declares none; it
// bounds every token limit the wire carries.
func buildPayload(protocol string, req translate.ChatRequest, model string, ceiling int) ([]byte, error) {
	switch protocol {
	case protoAnthropic:
		return buildAnthropicBody(req, model, ceiling)
	case protoResponses:
		return buildResponsesBody(req, model, ceiling)
	default:
		return buildChatBody(req, model, ceiling)
	}
}

func pathForProtocol(protocol string) string {
	switch protocol {
	case protoAnthropic:
		return pathMessages
	case protoResponses:
		return pathResponses
	default:
		return pathChat
	}
}

// openAIChatWire is the OpenAI chat-completions subset OpenCode accepts.
// Gateway-only ChatRequest members are never copied (one Marshal, no map round-trip).
type openAIChatWire struct {
	Model               string                  `json:"model"`
	Messages            []translate.ChatMessage `json:"messages"`
	Stream              bool                    `json:"stream"`
	MaxTokens           json.RawMessage         `json:"max_tokens,omitempty"`
	MaxCompletionTokens json.RawMessage         `json:"max_completion_tokens,omitempty"`
	Temperature         json.RawMessage         `json:"temperature,omitempty"`
	TopP                json.RawMessage         `json:"top_p,omitempty"`
	Stop                json.RawMessage         `json:"stop,omitempty"`
	ParallelToolCalls   *bool                   `json:"parallel_tool_calls,omitempty"`
	ResponseFormat      json.RawMessage         `json:"response_format,omitempty"`
	Tools               json.RawMessage         `json:"tools,omitempty"`
	ToolChoice          json.RawMessage         `json:"tool_choice,omitempty"`
	ReasoningEffort     json.RawMessage         `json:"reasoning_effort,omitempty"`
}

// buildChatBody serializes the internal chat request for Chat Completions.
// Developer roles become system. Gateway-only fields are omitted so the
// upstream sees an OpenAI chat body — typed sanitize + one marshal.
func buildChatBody(req translate.ChatRequest, model string, ceiling int) ([]byte, error) {
	req.Messages = translate.SanitizeChatMessages(req.Messages)
	rewriteDeveloperRoles(req.Messages)
	wire := openAIChatWire{
		Model:               model,
		Messages:            req.Messages,
		Stream:              true,
		MaxTokens:           clampWireTokens(req.MaxTokens, ceiling),
		MaxCompletionTokens: clampWireTokens(req.MaxCompletionTokens, ceiling),
		Temperature:         wireRaw(req.Temperature),
		TopP:                wireRaw(req.TopP),
		Stop:                wireRaw(req.Stop),
		ParallelToolCalls:   req.ParallelToolCalls,
		ResponseFormat:      wireRaw(req.ResponseFormat),
		Tools:               wireRaw(req.Tools),
		ToolChoice:          wireRaw(req.ToolChoice),
	}
	if effort := wireRaw(req.ReasoningEffort); len(effort) > 0 && !rawStringEqualFold(effort, "none") {
		wire.ReasoningEffort = effort
	}
	out, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func applyEnginePrepare(ctx context.Context, payload []byte) []byte {
	return engine.MaybePrepareJSON(ctx, "opencode", payload, func(m map[string]any) bool {
		if fn := loadEnginePrepare(); fn != nil {
			return fn(ctx, m)
		}
		return false
	})
}

func wireRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}

func rawStringEqualFold(raw json.RawMessage, want string) bool {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(value), want)
}

func rewriteDeveloperRoles(messages []translate.ChatMessage) {
	for i := range messages {
		if strings.EqualFold(strings.TrimSpace(messages[i].Role), "developer") {
			messages[i].Role = "system"
		}
	}
}

// PrepareBody rewrites an OpenAI chat body for the v2 Spec+Hooks path.
// Typed ChatRequest builds still use buildChatBody / Anthropic / Responses.
func PrepareBody(src []byte) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	prepareBodyObjLegacy(obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

func prepareBodyObjLegacy(obj map[string]any) {
	translate.SanitizeOpenAIWireMessages(obj)
	policy.ForceStreamTrue("opencode", obj)
	if msgs, ok := obj["messages"].([]any); ok {
		for _, mi := range msgs {
			m, ok := mi.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)
			if strings.EqualFold(strings.TrimSpace(role), "developer") {
				m["role"] = "system"
			}
		}
	}
}

func buildAnthropicBody(req translate.ChatRequest, model string, ceiling int) ([]byte, error) {
	systemParts := []string{}
	messages := make([]any, 0, len(req.Messages))
	for _, msg := range req.Messages {
		switch strings.ToLower(strings.TrimSpace(msg.Role)) {
		case "system", "developer":
			if text := messageText(msg.Content); strings.TrimSpace(text) != "" {
				systemParts = append(systemParts, text)
			}
		case "tool", "function":
			// Pass-through: drop id-less tool_result rather than invent "tool".
			toolUseID := firstNonEmpty(msg.ToolCallID, msg.Name)
			if toolUseID == "" {
				continue
			}
			result := map[string]any{
				"type":        "tool_result",
				"tool_use_id": toolUseID,
				"content":     toolResultContent(msg),
			}
			if msg.ToolResultIsError {
				result["is_error"] = true
			}
			messages = appendTurn(messages, "user", []any{result})
		case "assistant":
			messages = appendTurn(messages, "assistant", assistantBlocks(msg))
		default:
			messages = appendTurn(messages, "user", contentBlocks(msg.Content))
		}
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": requestMaxTokens(req, ceiling),
		"messages":   messages,
		"stream":     true,
	}
	if len(systemParts) > 0 {
		body["system"] = strings.Join(systemParts, "\n\n")
	}
	applySampling(body, req, true)
	if tools, choice, send := anthropicTools(req); send {
		if len(tools) > 0 {
			body["tools"] = tools
		}
		if choice != nil {
			body["tool_choice"] = choice
		}
	}
	return json.Marshal(body)
}

// appendTurn keeps Anthropic's alternating roles. Parallel tool results, and
// a user note that follows them, belong in one user message.
func appendTurn(messages []any, role string, blocks []any) []any {
	if len(blocks) == 0 {
		return messages
	}
	if n := len(messages); n > 0 {
		if prev, ok := messages[n-1].(map[string]any); ok && prev["role"] == role {
			if content, ok := prev["content"].([]any); ok {
				prev["content"] = append(content, blocks...)
				return messages
			}
		}
	}
	return append(messages, map[string]any{"role": role, "content": blocks})
}

func assistantBlocks(msg translate.ChatMessage) []any {
	blocks := make([]any, 0)
	if text := messageText(msg.Content); strings.TrimSpace(text) != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": text})
	}
	if len(msg.ToolCalls) == 0 {
		return blocks
	}
	var calls []map[string]any
	if json.Unmarshal(msg.ToolCalls, &calls) != nil {
		return blocks
	}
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
		if strings.TrimSpace(arguments) != "" {
			if json.Unmarshal([]byte(arguments), &input) != nil {
				input = map[string]any{}
			}
		}
		blocks = append(blocks, map[string]any{
			"type":  "tool_use",
			"id":    firstNonEmpty(id, newID("toolu_")),
			"name":  name,
			"input": input,
		})
	}
	return blocks
}

func buildResponsesBody(req translate.ChatRequest, model string, ceiling int) ([]byte, error) {
	instructions := []string{}
	input := make([]any, 0, len(req.Messages))
	for _, msg := range req.Messages {
		switch strings.ToLower(strings.TrimSpace(msg.Role)) {
		case "system", "developer":
			if text := messageText(msg.Content); strings.TrimSpace(text) != "" {
				instructions = append(instructions, text)
			}
		case "tool", "function":
			// Pass-through: drop id-less function_call_output rather than invent "tool".
			callID := firstNonEmpty(msg.ToolCallID, msg.Name)
			if callID == "" {
				continue
			}
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  messageText(msg.Content),
			})
		case "assistant":
			if text := messageText(msg.Content); strings.TrimSpace(text) != "" {
				input = append(input, map[string]any{
					"role":    "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": text}},
				})
			}
			input = append(input, responseFunctionCalls(msg.ToolCalls)...)
		default:
			input = append(input, map[string]any{
				"role":    "user",
				"content": responseUserContent(msg.Content),
			})
		}
	}
	body := map[string]any{
		"model":  model,
		"input":  input,
		"stream": true,
	}
	if len(instructions) > 0 {
		body["instructions"] = strings.Join(instructions, "\n\n")
	}
	if maxTokens := requestMaxTokens(req, ceiling); len(req.MaxTokens) > 0 || len(req.MaxCompletionTokens) > 0 {
		body["max_output_tokens"] = maxTokens
	}
	applySampling(body, req, false)
	if effort := forwardedEffort(req); effort != "" {
		body["reasoning"] = map[string]any{"effort": effort}
	}
	if tools, choice, send := responseTools(req); send {
		if len(tools) > 0 {
			body["tools"] = tools
		}
		if choice != nil {
			body["tool_choice"] = choice
		}
	}
	return json.Marshal(body)
}

func responseFunctionCalls(raw json.RawMessage) []any {
	if len(raw) == 0 {
		return nil
	}
	var calls []map[string]any
	if json.Unmarshal(raw, &calls) != nil {
		return nil
	}
	out := make([]any, 0, len(calls))
	for _, call := range calls {
		id, _ := call["id"].(string)
		function, _ := call["function"].(map[string]any)
		name, _ := function["name"].(string)
		if strings.TrimSpace(name) == "" {
			// Pass-through: drop nameless function_call rather than invent "tool".
			continue
		}
		arguments, _ := function["arguments"].(string)
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		out = append(out, map[string]any{
			"type":      "function_call",
			"call_id":   firstNonEmpty(id, newID("call_")),
			"name":      name,
			"arguments": arguments,
		})
	}
	return out
}

func responseUserContent(content any) []any {
	switch value := content.(type) {
	case string:
		return []any{map[string]any{"type": "input_text", "text": value}}
	case []any:
		parts := make([]any, 0, len(value))
		for _, raw := range value {
			part, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if text, ok := part["text"].(string); ok && strings.TrimSpace(text) != "" {
				parts = append(parts, map[string]any{"type": "input_text", "text": text})
				continue
			}
			if url := imageURLValue(part["image_url"]); url != "" {
				parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
			}
		}
		if len(parts) > 0 {
			return parts
		}
	}
	return []any{map[string]any{"type": "input_text", "text": ""}}
}

func forwardedEffort(req translate.ChatRequest) string {
	raw := strings.TrimSpace(string(req.ReasoningEffort))
	if raw == "" || raw == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(req.ReasoningEffort, &text) == nil {
		text = strings.TrimSpace(text)
		if text == "" || strings.EqualFold(text, "none") {
			return ""
		}
		return text
	}
	return ""
}

func applySampling(body map[string]any, req translate.ChatRequest, anthropic bool) {
	if value, ok := jsonNumber(req.Temperature); ok {
		body["temperature"] = value
	}
	if value, ok := jsonNumber(req.TopP); ok {
		body["top_p"] = value
	}
	if stops := jsonStrings(req.Stop); len(stops) > 0 {
		if anthropic {
			body["stop_sequences"] = stops
		} else {
			body["stop"] = stops
		}
	}
}

func anthropicTools(req translate.ChatRequest) ([]any, map[string]any, bool) {
	tools := decodeTools(req.Tools)
	choice, send := anthropicToolChoice(req.ToolChoice, req.ParallelToolCalls)
	if !send {
		return nil, nil, false
	}
	out := make([]any, 0, len(tools))
	for _, tool := range tools {
		typ, _ := tool["type"].(string)
		function, _ := tool["function"].(map[string]any)
		name, _ := function["name"].(string)
		if !strings.EqualFold(typ, "function") || strings.TrimSpace(name) == "" {
			continue
		}
		params := function["parameters"]
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		entry := map[string]any{"name": name, "input_schema": params}
		if description, _ := function["description"].(string); description != "" {
			entry["description"] = description
		}
		out = append(out, entry)
	}
	return out, choice, true
}

func responseTools(req translate.ChatRequest) ([]any, any, bool) {
	tools := decodeTools(req.Tools)
	choice, send := responseToolChoice(req.ToolChoice)
	if !send {
		return nil, nil, false
	}
	out := make([]any, 0, len(tools))
	for _, tool := range tools {
		typ, _ := tool["type"].(string)
		function, _ := tool["function"].(map[string]any)
		name, _ := function["name"].(string)
		if !strings.EqualFold(typ, "function") || strings.TrimSpace(name) == "" {
			continue
		}
		params := function["parameters"]
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		entry := map[string]any{"type": "function", "name": name, "parameters": params}
		if description, _ := function["description"].(string); description != "" {
			entry["description"] = description
		}
		out = append(out, entry)
	}
	return out, choice, true
}

func decodeTools(raw json.RawMessage) []map[string]any {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	var tools []map[string]any
	if json.Unmarshal(raw, &tools) != nil {
		return nil
	}
	return tools
}

func anthropicToolChoice(raw json.RawMessage, parallel *bool) (map[string]any, bool) {
	parallelDisabled := parallel != nil && !*parallel
	choice := map[string]any{}
	if len(raw) > 0 && strings.TrimSpace(string(raw)) != "null" {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			switch strings.ToLower(strings.TrimSpace(text)) {
			case "none":
				return nil, false
			case "required", "any":
				choice["type"] = "any"
			case "auto":
				choice["type"] = "auto"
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

func responseToolChoice(raw json.RawMessage) (any, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil, true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "none":
			return nil, false
		case "required", "any":
			return "required", true
		case "auto":
			return "auto", true
		}
		return nil, true
	}
	var object map[string]any
	if json.Unmarshal(raw, &object) != nil {
		return nil, true
	}
	typ, _ := object["type"].(string)
	if strings.EqualFold(typ, "function") {
		function, _ := object["function"].(map[string]any)
		name, _ := function["name"].(string)
		if name = strings.TrimSpace(name); name != "" {
			return map[string]any{"type": "function", "name": name}, true
		}
	}
	if strings.EqualFold(typ, "none") {
		return nil, false
	}
	return nil, true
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
			if block, ok := anthropicImageBlock(part); ok {
				blocks = append(blocks, block)
				continue
			}
			if text, ok := part["text"].(string); ok {
				blocks = append(blocks, map[string]any{"type": "text", "text": text})
			}
		}
		if len(blocks) > 0 {
			return blocks
		}
	}
	return []any{map[string]any{"type": "text", "text": ""}}
}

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

func anthropicImageBlock(part map[string]any) (map[string]any, bool) {
	if blockType, _ := part["type"].(string); blockType == "image" {
		if source, ok := part["source"].(map[string]any); ok {
			return map[string]any{"type": "image", "source": source}, true
		}
	}
	url := imageURLValue(part["image_url"])
	if url == "" {
		return nil, false
	}
	if mediaType, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,"); ok && mediaType != "" && data != "" {
		return map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "base64", "media_type": mediaType, "data": data},
		}, true
	}
	if strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") {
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
	default:
		return ""
	}
}

// requestMaxTokens resolves the Anthropic Messages max_tokens, which the
// protocol requires on every call. The protocol default fills that gap; the
// declared ceiling then bounds whatever the client asked for, default included.
func requestMaxTokens(req translate.ChatRequest, ceiling int) int {
	limit := providers.RequestedMaxOutputTokens(req)
	switch {
	case limit > 0:
	case clientSentTokenLimit(req):
		// Client sent a member; replace unusable values rather than invent on omit.
		policy.LogInvent("opencode", "max_tokens", "protocol_override", strconv.Itoa(defaultMaxTokens))
		limit = defaultMaxTokens
	default:
		policy.LogInvent("opencode", "max_tokens", "protocol_required", strconv.Itoa(defaultMaxTokens))
		limit = defaultMaxTokens
	}
	return providers.ClampToCeiling(limit, ceiling)
}

// clientSentTokenLimit reports whether the client supplied either token member
// at all, including an unusable value. It separates "omitted" (protocol
// required) from "sent something we cannot use" (protocol override) for logs.
func clientSentTokenLimit(req translate.ChatRequest) bool {
	for _, raw := range []json.RawMessage{req.MaxTokens, req.MaxCompletionTokens} {
		if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
			continue
		}
		return true
	}
	return false
}

// clampWireTokens bounds a pass-through token member by the declared ceiling.
// A member already inside the ceiling keeps its original JSON form; only an
// over-ceiling value is rewritten, and an unparsable one is left untouched.
func clampWireTokens(raw json.RawMessage, ceiling int) json.RawMessage {
	raw = wireRaw(raw)
	if len(raw) == 0 || ceiling <= 0 {
		return raw
	}
	var number int
	if err := json.Unmarshal(raw, &number); err != nil || number <= ceiling {
		return raw
	}
	clamped, err := json.Marshal(ceiling)
	if err != nil {
		return raw
	}
	return clamped
}

func jsonNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return 0, false
	}
	var value float64
	if json.Unmarshal(raw, &value) == nil {
		return value, true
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
	if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if text := strings.TrimSpace(item); text != "" {
			out = append(out, text)
		}
	}
	return out
}

func newID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return prefix + "fallback"
	}
	return prefix + hex.EncodeToString(buf[:])
}
