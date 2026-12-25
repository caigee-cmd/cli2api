package translate

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/policy"
)

// UpstreamProtocol names the wire dialect a provider endpoint expects.
// It is provider-local metadata: the gateway always speaks chat completions.
type UpstreamProtocol string

const (
	UpstreamOpenAI    UpstreamProtocol = "openai"
	UpstreamAnthropic UpstreamProtocol = "anthropic"
	UpstreamResponses UpstreamProtocol = "responses"
)

// upstreamDefaultMaxTokens is the Anthropic and Responses default when the
// client omits max_tokens. It is a wire default, not a catalog ceiling.
const upstreamDefaultMaxTokens = 8192

// BuildUpstreamBody serializes the internal chat request for one upstream
// protocol. OpenAI chat keeps the body mostly as-is (the gateway dialect is
// OpenAI), Anthropic and Responses are rebuilt from the chat form.
func BuildUpstreamBody(protocol UpstreamProtocol, req ChatRequest, model string) ([]byte, error) {
	req.Messages = normalizeChatMessages(req.Messages)
	switch protocol {
	case UpstreamAnthropic:
		return buildAnthropicBody(req, model)
	case UpstreamResponses:
		return buildResponsesBody(req, model)
	default:
		return buildOpenAIChatBody(req, model)
	}
}

// normalizeChatMessages repairs conversation shapes that every upstream rejects
// before inference: orphan tool results, incomplete tool rounds and empty
// assistant turns. Complete rounds are copied unchanged. An incomplete round
// keeps assistant tool_calls and stubs empty tool-role messages for missing
// call ids so the tool structure survives for the next turn instead of being
// flattened into user prose.
func normalizeChatMessages(messages []ChatMessage) []ChatMessage {
	if len(messages) == 0 {
		return nil
	}
	cleaned := make([]ChatMessage, 0, len(messages))
	for i := 0; i < len(messages); {
		message := messages[i]
		role := strings.ToLower(strings.TrimSpace(message.Role))
		if role == "assistant" && len(message.ToolCalls) > 0 {
			j := i + 1
			results := make([]ChatMessage, 0)
			for j < len(messages) {
				nextRole := strings.ToLower(strings.TrimSpace(messages[j].Role))
				if nextRole != "tool" && nextRole != "function" {
					break
				}
				results = append(results, messages[j])
				j++
			}
			message.ToolCalls = canonicalUpstreamToolCalls(message.ToolCalls)
			if len(message.ToolCalls) == 0 {
				// Pass-through: nameless tool_calls were dropped — do not stub
				// orphan results or keep an empty assistant shell.
				if !emptyUpstreamMessage(message) {
					cleaned = append(cleaned, message)
				}
				i = j
				continue
			}
			cleaned = append(cleaned, message)
			cleaned = append(cleaned, completeOrStubToolResults(message.ToolCalls, results)...)
			i = j
			continue
		}
		if role == "tool" || role == "function" {
			cleaned = append(cleaned, toolResultAsUser(message))
			i++
			continue
		}
		if role == "assistant" && emptyUpstreamMessage(message) {
			i++
			continue
		}
		cleaned = append(cleaned, message)
		i++
	}
	return cleaned
}

// completeOrStubToolResults keeps paired tool results and invents empty
// tool-role stubs for call ids that never received a result.
func completeOrStubToolResults(rawCalls json.RawMessage, results []ChatMessage) []ChatMessage {
	calls := parseUpstreamToolCalls(rawCalls)
	byID := make(map[string]ChatMessage, len(results))
	for _, result := range results {
		id := strings.TrimSpace(result.ToolCallID)
		if id == "" {
			continue
		}
		if _, exists := byID[id]; exists {
			continue
		}
		byID[id] = result
	}
	out := make([]ChatMessage, 0, len(calls))
	for _, call := range calls {
		id := strings.TrimSpace(call.ID)
		if id == "" {
			continue
		}
		if result, ok := byID[id]; ok {
			result.Role = "tool"
			result.ToolCallID = id
			out = append(out, result)
			continue
		}
		out = append(out, ChatMessage{Role: "tool", ToolCallID: id, Content: ""})
	}
	return out
}

type upstreamToolCall struct {
	ID string
}

func parseUpstreamToolCalls(raw json.RawMessage) []upstreamToolCall {
	if len(raw) == 0 {
		return nil
	}
	var calls []map[string]any
	if json.Unmarshal(raw, &calls) != nil {
		return nil
	}
	out := make([]upstreamToolCall, 0, len(calls))
	for _, call := range calls {
		id, _ := call["id"].(string)
		out = append(out, upstreamToolCall{ID: id})
	}
	return out
}

// canonicalUpstreamToolCalls rebuilds only the fields every OpenAI-compatible
// upstream agrees on. Clients replay tool calls with missing type, missing
// arguments or arguments that are not valid JSON; those are deterministic 400s
// even when the tool round itself is complete.
func canonicalUpstreamToolCalls(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var calls []map[string]any
	if json.Unmarshal(raw, &calls) != nil {
		return raw
	}
	out := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		id, _ := call["id"].(string)
		if strings.TrimSpace(id) == "" {
			id = upstreamNewID("call_")
		}
		name := ""
		arguments := "{}"
		if function, ok := call["function"].(map[string]any); ok {
			name, _ = function["name"].(string)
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
		if strings.TrimSpace(name) == "" {
			// Pass-through: do not invent name "tool" for an empty/omitted
			// function name — drop the invalid call instead.
			continue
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
	if len(out) == 0 {
		return nil
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return encoded
}

func emptyUpstreamMessage(message ChatMessage) bool {
	if len(message.ToolCalls) > 0 || len(message.ToolResultImages) > 0 {
		return false
	}
	if strings.TrimSpace(message.ReasoningContent) != "" {
		return false
	}
	switch content := message.Content.(type) {
	case []any:
		return len(content) == 0
	case string:
		return strings.TrimSpace(content) == ""
	default:
		return content == nil
	}
}

func toolResultAsUser(message ChatMessage) ChatMessage {
	text := strings.TrimSpace(upstreamMessageText(message.Content))
	if text == "" {
		if len(message.ToolResultImages) > 0 {
			text = "[tool returned " + pluralImages(len(message.ToolResultImages)) + "]"
		} else {
			text = "(no output)"
		}
	}
	id := strings.TrimSpace(message.ToolCallID)
	if id == "" {
		id = strings.TrimSpace(message.Name)
	}
	marker := "[tool result]"
	if id != "" {
		marker = "[tool result " + id + "]"
	}
	return ChatMessage{Role: "user", Content: marker + "\n" + text}
}

func pluralImages(count int) string {
	if count == 1 {
		return "1 image"
	}
	return fmt.Sprintf("%d images", count)
}

// openAIChatWire is the OpenAI chat-completions subset sent upstream.
// Gateway-only ChatRequest members (thinking switches, Anthropic top_k, …)
// are never copied here, so builders avoid Marshal→map→delete→Marshal.
type openAIChatWire struct {
	Model               string          `json:"model"`
	Messages            []ChatMessage   `json:"messages"`
	Stream              bool            `json:"stream"`
	MaxTokens           json.RawMessage `json:"max_tokens,omitempty"`
	MaxCompletionTokens json.RawMessage `json:"max_completion_tokens,omitempty"`
	Temperature         json.RawMessage `json:"temperature,omitempty"`
	TopP                json.RawMessage `json:"top_p,omitempty"`
	Stop                json.RawMessage `json:"stop,omitempty"`
	ParallelToolCalls   *bool           `json:"parallel_tool_calls,omitempty"`
	ResponseFormat      json.RawMessage `json:"response_format,omitempty"`
	Tools               json.RawMessage `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	ReasoningEffort     json.RawMessage `json:"reasoning_effort,omitempty"`
}

// buildOpenAIChatBody serializes the internal chat request for Chat
// Completions. Developer roles become system. Gateway-only fields are omitted
// so the upstream sees a plain OpenAI chat body — one Marshal, no map round-trip.
func buildOpenAIChatBody(req ChatRequest, model string) ([]byte, error) {
	// Typed sanitize folds gateway-only tool_result_* before the single marshal.
	req.Messages = SanitizeChatMessages(req.Messages)
	rewriteTypedDeveloperRoles(req.Messages)
	wire := openAIChatWire{
		Model:               model,
		Messages:            req.Messages,
		Stream:              true, // ChatRequest.Stream collapses omit/false; force SSE.
		MaxTokens:           wireRaw(req.MaxTokens),
		MaxCompletionTokens: wireRaw(req.MaxCompletionTokens),
		Temperature:         wireRaw(req.Temperature),
		TopP:                wireRaw(req.TopP),
		Stop:                wireRaw(req.Stop),
		ParallelToolCalls:   req.ParallelToolCalls,
		ResponseFormat:      wireRaw(req.ResponseFormat),
		Tools:               wireRaw(req.Tools),
		ToolChoice:          wireRaw(req.ToolChoice),
	}
	// Pass-through: do not invent stream_options.include_usage. ChatRequest has
	// no StreamOptions field, so a structured build never carries one; raw
	// RewriteOpenAIChatBody still preserves a client-supplied object.
	if effort := wireRaw(req.ReasoningEffort); len(effort) > 0 && !rawStringEqualFold(effort, "none") {
		wire.ReasoningEffort = effort
	}
	return json.Marshal(wire)
}

// wireRaw drops empty / JSON-null RawMessage values so omitempty stays omit.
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

func rewriteTypedDeveloperRoles(messages []ChatMessage) {
	for i := range messages {
		if strings.EqualFold(strings.TrimSpace(messages[i].Role), "developer") {
			messages[i].Role = "system"
		}
	}
}

// NormalizeChatMessages exposes the tool-round repair used by the protocol
// builders to providers that marshal ChatMessage directly. It is idempotent.
func NormalizeChatMessages(messages []ChatMessage) []ChatMessage {
	return normalizeChatMessages(messages)
}

// SanitizeChatMessages folds gateway-only tool metadata into OpenAI wire
// content on typed messages. tool_result_images become image_url parts when the
// URL is a data: or http(s) vision URL; otherwise they fall back to text
// markers. tool_result_is_error is cleared. Providers that marshal ChatMessage
// directly should call this before a single json.Marshal so they never pay a
// map round-trip just to strip those fields.
//
// When nothing needs rewriting the input slice is returned unchanged.
func SanitizeChatMessages(messages []ChatMessage) []ChatMessage {
	if len(messages) == 0 {
		return messages
	}
	need := false
	for i := range messages {
		if messages[i].ToolResultIsError || len(messages[i].ToolResultImages) > 0 {
			need = true
			break
		}
	}
	if !need {
		return messages
	}
	out := append([]ChatMessage(nil), messages...)
	for i := range out {
		sanitizeChatMessage(&out[i])
	}
	return out
}

func sanitizeChatMessage(message *ChatMessage) {
	message.ToolResultIsError = false
	images := message.ToolResultImages
	if len(images) == 0 {
		message.ToolResultImages = nil
		return
	}
	message.ToolResultImages = nil
	visionParts := make([]any, 0, len(images))
	markers := make([]string, 0, len(images))
	for _, image := range images {
		part, _ := image.(map[string]any)
		url := upstreamImageURLValue(part["image_url"])
		if upstreamVisionImageURL(url) {
			visionParts = append(visionParts, map[string]any{
				"type":      "image_url",
				"image_url": map[string]any{"url": url},
			})
			continue
		}
		if url == "" {
			markers = append(markers, "[tool returned an image]")
			continue
		}
		markers = append(markers, "[tool returned image: "+url+"]")
	}
	if len(visionParts) > 0 {
		parts := openAIWireContentParts(message.Content)
		if markerText := strings.Join(markers, "\n"); markerText != "" {
			parts = append(parts, map[string]any{"type": "text", "text": markerText})
		}
		message.Content = append(parts, visionParts...)
		return
	}
	markerText := strings.Join(markers, "\n")
	switch content := message.Content.(type) {
	case string:
		if strings.TrimSpace(content) == "" {
			message.Content = markerText
		} else {
			message.Content = content + "\n" + markerText
		}
	case []any:
		message.Content = append(content, map[string]any{"type": "text", "text": markerText})
	default:
		message.Content = markerText
	}
}

// SanitizeOpenAIWireMessages removes gateway-only tool metadata from a decoded
// OpenAI chat body. tool_result_images become image_url content parts when the
// URL is a data: or http(s) vision URL; otherwise they fall back to text
// markers. Shared by direct-marshaling providers so they cannot leak fields
// the builder would strip.
func SanitizeOpenAIWireMessages(obj map[string]any) {
	messages, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	for _, raw := range messages {
		message, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		delete(message, "tool_result_is_error")
		images, ok := message["tool_result_images"].([]any)
		if !ok {
			continue
		}
		delete(message, "tool_result_images")
		if len(images) == 0 {
			continue
		}
		visionParts := make([]any, 0, len(images))
		markers := make([]string, 0, len(images))
		for _, image := range images {
			part, _ := image.(map[string]any)
			url := upstreamImageURLValue(part["image_url"])
			if upstreamVisionImageURL(url) {
				visionParts = append(visionParts, map[string]any{
					"type":      "image_url",
					"image_url": map[string]any{"url": url},
				})
				continue
			}
			if url == "" {
				markers = append(markers, "[tool returned an image]")
				continue
			}
			markers = append(markers, "[tool returned image: "+url+"]")
		}
		if len(visionParts) > 0 {
			parts := openAIWireContentParts(message["content"])
			if markerText := strings.Join(markers, "\n"); markerText != "" {
				parts = append(parts, map[string]any{"type": "text", "text": markerText})
			}
			message["content"] = append(parts, visionParts...)
			continue
		}
		markerText := strings.Join(markers, "\n")
		switch content := message["content"].(type) {
		case string:
			if strings.TrimSpace(content) == "" {
				message["content"] = markerText
			} else {
				message["content"] = content + "\n" + markerText
			}
		case []any:
			message["content"] = append(content, map[string]any{"type": "text", "text": markerText})
		default:
			message["content"] = markerText
		}
	}
}

// upstreamVisionImageURL reports URLs that OpenAI-compatible vision models
// accept as image_url parts. Non-URL blobs stay as text markers.
func upstreamVisionImageURL(url string) bool {
	trimmed := strings.TrimSpace(url)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	return strings.HasPrefix(lower, "data:image/") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://")
}

func openAIWireContentParts(content any) []any {
	switch value := content.(type) {
	case []any:
		if len(value) == 0 {
			return nil
		}
		return append([]any{}, value...)
	case string:
		if strings.TrimSpace(value) == "" {
			return nil
		}
		return []any{map[string]any{"type": "text", "text": value}}
	default:
		return nil
	}
}

func buildAnthropicBody(req ChatRequest, model string) ([]byte, error) {
	systemParts := []string{}
	messages := make([]any, 0, len(req.Messages))
	for _, msg := range req.Messages {
		switch strings.ToLower(strings.TrimSpace(msg.Role)) {
		case "system", "developer":
			if text := upstreamMessageText(msg.Content); strings.TrimSpace(text) != "" {
				systemParts = append(systemParts, text)
			}
		case "tool", "function":
			// Pass-through: drop id-less tool_result rather than invent "tool".
			toolUseID := upstreamFirstNonEmpty(msg.ToolCallID, msg.Name)
			if toolUseID == "" {
				continue
			}
			result := map[string]any{
				"type":        "tool_result",
				"tool_use_id": toolUseID,
				"content":     upstreamToolResultContent(msg),
			}
			if msg.ToolResultIsError {
				result["is_error"] = true
			}
			messages = appendUpstreamTurn(messages, "user", []any{result})
		case "assistant":
			messages = appendUpstreamTurn(messages, "assistant", upstreamAssistantBlocks(msg))
		default:
			messages = appendUpstreamTurn(messages, "user", upstreamContentBlocks(msg.Content))
		}
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("anthropic messages required")
	}
	// Anthropic requires the first message to be user. Agent clients can resume
	// a truncated conversation at an assistant turn; keep the assistant text but
	// put a synthetic user turn first rather than sending a shape the API rejects.
	if first, ok := messages[0].(map[string]any); ok && first["role"] == "assistant" {
		messages = append([]any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "..."}}}}, messages...)
	}
	body := map[string]any{
		"model":      model,
		"max_tokens": upstreamRequestMaxTokens(req),
		"messages":   messages,
		"stream":     true,
	}
	if len(systemParts) > 0 {
		body["system"] = strings.Join(systemParts, "\n\n")
	}
	applyUpstreamSampling(body, req, true, true)
	if topK, ok := upstreamJSONNumber(req.TopK); ok {
		body["top_k"] = topK
	}
	// Anthropic extended thinking is a request-level object, not a sampling
	// knob. Forward the client's object only for same-protocol upstreams;
	// OpenAI-body builders strip it because OpenAI rejects the field.
	if len(req.Thinking) > 0 && string(req.Thinking) != "null" && json.Valid(req.Thinking) {
		body["thinking"] = json.RawMessage(req.Thinking)
	}
	if tools, choice, send := upstreamAnthropicTools(req); send {
		if len(tools) > 0 {
			body["tools"] = tools
		}
		if choice != nil {
			body["tool_choice"] = choice
		}
	}
	return json.Marshal(body)
}

// appendUpstreamTurn keeps Anthropic's alternating roles. Parallel tool
// results, and a user note that follows them, belong in one user message.
func appendUpstreamTurn(messages []any, role string, blocks []any) []any {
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

func upstreamAssistantBlocks(msg ChatMessage) []any {
	blocks := make([]any, 0)
	if text := upstreamMessageText(msg.Content); strings.TrimSpace(text) != "" {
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
			"id":    upstreamFirstNonEmpty(id, upstreamNewID("toolu_")),
			"name":  name,
			"input": input,
		})
	}
	return blocks
}

func buildResponsesBody(req ChatRequest, model string) ([]byte, error) {
	instructions := []string{}
	input := make([]any, 0, len(req.Messages))
	for _, msg := range req.Messages {
		switch strings.ToLower(strings.TrimSpace(msg.Role)) {
		case "system", "developer":
			if text := upstreamMessageText(msg.Content); strings.TrimSpace(text) != "" {
				instructions = append(instructions, text)
			}
		case "tool", "function":
			// Pass-through: drop id-less function_call_output rather than invent "tool".
			callID := upstreamFirstNonEmpty(msg.ToolCallID, msg.Name)
			if callID == "" {
				continue
			}
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": callID,
				"output":  upstreamResponseToolOutput(msg),
			})
		case "assistant":
			if text := upstreamMessageText(msg.Content); strings.TrimSpace(text) != "" {
				input = append(input, map[string]any{
					"role":    "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": text}},
				})
			}
			input = append(input, upstreamResponseFunctionCalls(msg.ToolCalls)...)
		default:
			input = append(input, map[string]any{
				"role":    "user",
				"content": upstreamResponseUserContent(msg.Content),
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
	if len(req.MaxTokens) > 0 || len(req.MaxCompletionTokens) > 0 {
		body["max_output_tokens"] = upstreamRequestMaxTokens(req)
	}
	applyUpstreamSampling(body, req, false, false)
	if req.ParallelToolCalls != nil {
		body["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	if effort := upstreamForwardedEffort(req); effort != "" {
		body["reasoning"] = map[string]any{"effort": effort}
	}
	if format, ok := upstreamResponsesTextFormat(req.ResponseFormat); ok {
		body["text"] = map[string]any{"format": format}
	}
	if tools, choice, send := upstreamResponseTools(req); send {
		if len(tools) > 0 {
			body["tools"] = tools
		}
		if choice != nil {
			body["tool_choice"] = choice
		}
	}
	return json.Marshal(body)
}

func upstreamResponseToolOutput(msg ChatMessage) any {
	text := upstreamMessageText(msg.Content)
	if len(msg.ToolResultImages) == 0 {
		return text
	}
	parts := make([]any, 0, len(msg.ToolResultImages)+1)
	if strings.TrimSpace(text) != "" {
		parts = append(parts, map[string]any{"type": "input_text", "text": text})
	}
	for _, raw := range msg.ToolResultImages {
		part, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if url := upstreamImageURLValue(part["image_url"]); url != "" {
			parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
		}
	}
	if len(parts) == 0 {
		return text
	}
	return parts
}

func upstreamResponseFunctionCalls(raw json.RawMessage) []any {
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
			"call_id":   upstreamFirstNonEmpty(id, upstreamNewID("call_")),
			"name":      name,
			"arguments": arguments,
		})
	}
	return out
}

func upstreamResponseUserContent(content any) []any {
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
			if url := upstreamImageURLValue(part["image_url"]); url != "" {
				parts = append(parts, map[string]any{"type": "input_image", "image_url": url})
				continue
			}
			if fileData := upstreamFileDataValue(part); fileData != "" {
				entry := map[string]any{"type": "input_file", "file_data": fileData}
				if fileName := upstreamFileNameValue(part); fileName != "" {
					entry["filename"] = fileName
				}
				parts = append(parts, entry)
			}
		}
		if len(parts) > 0 {
			return parts
		}
	}
	return []any{map[string]any{"type": "input_text", "text": ""}}
}

func upstreamResponsesTextFormat(raw json.RawMessage) (map[string]any, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil, false
	}
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return nil, false
	}
	formatType, _ := obj["type"].(string)
	switch strings.ToLower(strings.TrimSpace(formatType)) {
	case "text":
		return nil, false
	case "json_object":
		return map[string]any{"type": "json_object"}, true
	case "json_schema":
		nested, _ := obj["json_schema"].(map[string]any)
		if nested == nil {
			nested = obj
		}
		name, _ := nested["name"].(string)
		schema, hasSchema := nested["schema"]
		if strings.TrimSpace(name) == "" || !hasSchema || schema == nil {
			return nil, false
		}
		format := map[string]any{"type": "json_schema", "name": name, "schema": schema}
		if description, _ := nested["description"].(string); description != "" {
			format["description"] = description
		}
		if strict, ok := nested["strict"].(bool); ok {
			format["strict"] = strict
		}
		return format, true
	default:
		return nil, false
	}
}

func upstreamForwardedEffort(req ChatRequest) string {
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

func applyUpstreamSampling(body map[string]any, req ChatRequest, anthropic, includeStop bool) {
	temperature, hasTemperature := upstreamJSONNumber(req.Temperature)
	if hasTemperature {
		body["temperature"] = temperature
	}
	// Several recent Claude models reject temperature and top_p together, so
	// Anthropic keeps temperature when both are present.
	if topP, ok := upstreamJSONNumber(req.TopP); ok && !(anthropic && hasTemperature) {
		body["top_p"] = topP
	}
	if !includeStop {
		// OpenAI Responses has no stop parameter; forwarding it is a 400.
		return
	}
	if stops := upstreamJSONStrings(req.Stop); len(stops) > 0 {
		if anthropic {
			body["stop_sequences"] = stops
		} else {
			body["stop"] = stops
		}
	}
}

func upstreamAnthropicTools(req ChatRequest) ([]any, map[string]any, bool) {
	tools := upstreamDecodeTools(req.Tools)
	choice, send := upstreamAnthropicToolChoice(req.ToolChoice, req.ParallelToolCalls)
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

func upstreamResponseTools(req ChatRequest) ([]any, any, bool) {
	tools := upstreamDecodeTools(req.Tools)
	choice, send := upstreamResponseToolChoice(req.ToolChoice)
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

func upstreamDecodeTools(raw json.RawMessage) []map[string]any {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	var tools []map[string]any
	if json.Unmarshal(raw, &tools) != nil {
		return nil
	}
	return tools
}

func upstreamAnthropicToolChoice(raw json.RawMessage, parallel *bool) (map[string]any, bool) {
	parallelDisabled := parallel != nil && !*parallel
	choice := map[string]any{}
	if len(raw) > 0 && strings.TrimSpace(string(raw)) != "null" {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			switch strings.ToLower(strings.TrimSpace(text)) {
			case "none":
				choice["type"] = "none"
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
					choice["type"] = "none"
				case "function", "custom":
					function, _ := object["function"].(map[string]any)
					name, _ := function["name"].(string)
					if name == "" {
						name, _ = object["name"].(string)
					}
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
	if parallelDisabled && choice["type"] != "none" {
		choice["disable_parallel_tool_use"] = true
	}
	return choice, true
}

func upstreamResponseToolChoice(raw json.RawMessage) (any, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil, true
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "none":
			return "none", true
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
	if strings.EqualFold(typ, "function") || strings.EqualFold(typ, "custom") {
		function, _ := object["function"].(map[string]any)
		name, _ := function["name"].(string)
		if name == "" {
			name, _ = object["name"].(string)
		}
		if name = strings.TrimSpace(name); name != "" {
			return map[string]any{"type": "function", "name": name}, true
		}
	}
	if strings.EqualFold(typ, "none") {
		return "none", true
	}
	return nil, true
}

func upstreamMessageText(content any) string {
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

func upstreamContentBlocks(content any) []any {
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
			if block, ok := upstreamAnthropicImageBlock(part); ok {
				blocks = append(blocks, block)
				continue
			}
			if block, ok := upstreamAnthropicDocumentBlock(part); ok {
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

func upstreamToolResultContent(msg ChatMessage) any {
	text := upstreamMessageText(msg.Content)
	if len(msg.ToolResultImages) == 0 {
		if strings.TrimSpace(text) == "" {
			return "(no output)"
		}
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
		if block, ok := upstreamAnthropicImageBlock(part); ok {
			blocks = append(blocks, block)
		}
	}
	if len(blocks) == 0 {
		return text
	}
	return blocks
}

func upstreamAnthropicDocumentBlock(part map[string]any) (map[string]any, bool) {
	blockType, _ := part["type"].(string)
	if blockType == "document" {
		if source, ok := part["source"].(map[string]any); ok {
			block := map[string]any{"type": "document", "source": source}
			if title, _ := part["title"].(string); title != "" {
				block["title"] = title
			}
			return block, true
		}
	}
	// OpenAI Chat file parts and Responses input_file parts both carry a data
	// URI. Anthropic document blocks carry the base64 payload directly.
	fileData := ""
	fileName := ""
	switch blockType {
	case "file":
		if file, ok := part["file"].(map[string]any); ok {
			fileData, _ = file["file_data"].(string)
			fileName, _ = file["filename"].(string)
		}
	case "input_file":
		fileData, _ = part["file_data"].(string)
		fileName, _ = part["filename"].(string)
	}
	mediaType, data, ok := strings.Cut(strings.TrimPrefix(fileData, "data:"), ";base64,")
	if !ok || mediaType == "" || data == "" || mediaType != "application/pdf" {
		return nil, false
	}
	block := map[string]any{
		"type":   "document",
		"source": map[string]any{"type": "base64", "media_type": mediaType, "data": data},
	}
	if fileName != "" {
		block["title"] = fileName
	}
	return block, true
}

func upstreamAnthropicImageBlock(part map[string]any) (map[string]any, bool) {
	if blockType, _ := part["type"].(string); blockType == "image" {
		if source, ok := part["source"].(map[string]any); ok {
			return map[string]any{"type": "image", "source": source}, true
		}
	}
	url := upstreamImageURLValue(part["image_url"])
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

func upstreamFileDataValue(part map[string]any) string {
	if blockType, _ := part["type"].(string); blockType != "file" && blockType != "input_file" {
		return ""
	}
	if file, ok := part["file"].(map[string]any); ok {
		if data, _ := file["file_data"].(string); data != "" {
			return data
		}
	}
	if data, _ := part["file_data"].(string); data != "" {
		return data
	}
	return ""
}

func upstreamFileNameValue(part map[string]any) string {
	if file, ok := part["file"].(map[string]any); ok {
		if name, _ := file["filename"].(string); name != "" {
			return name
		}
	}
	name, _ := part["filename"].(string)
	return name
}

func upstreamImageURLValue(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		url, _ := typed["url"].(string)
		return url
	case map[string]string:
		return typed["url"]
	default:
		return ""
	}
}

func upstreamRequestMaxTokens(req ChatRequest) int {
	raw := req.MaxTokens
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		raw = req.MaxCompletionTokens
	}
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		policy.LogInvent("translate", "max_tokens", "protocol_required", "8192")
		return upstreamDefaultMaxTokens
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil || value <= 0 {
		// Client sent a member; replace unusable values rather than invent on omit.
		policy.LogInvent("translate", "max_tokens", "protocol_override", "8192")
		return upstreamDefaultMaxTokens
	}
	return value
}

func upstreamJSONNumber(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return 0, false
	}
	var value float64
	if json.Unmarshal(raw, &value) == nil {
		return value, true
	}
	return 0, false
}

func upstreamJSONStrings(raw json.RawMessage) []string {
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

func upstreamNewID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return prefix + "fallback"
	}
	return prefix + hex.EncodeToString(buf[:])
}

func upstreamFirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
