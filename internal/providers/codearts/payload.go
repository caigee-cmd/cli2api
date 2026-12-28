package codearts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// buildChatBody maps the internal request to the native CodeArts
// chat-completions shape. The upstream accepts the OpenAI wire format, with two
// deviations: tool_choice must be a string, and max_tokens is the only cap.
func buildChatBody(ctx context.Context, accountID string, req translate.ChatRequest, model, level string, allowImages bool) (map[string]any, error) {
	tools, choice, err := nativeTools(req.Tools, req.ToolChoice)
	if err != nil {
		return nil, err
	}
	messages, err := upstreamMessages(req.Messages, model, allowImages)
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, fmt.Errorf("codearts request has no messages")
	}
	chatID := chatIDFor(accountID, providers.ConversationFromContext(ctx), req.Messages)
	// stream is protocol scaffolding on this rebuilt body (client stream is not
	// read). Fill silently — no per-request LogInvent.
	body := map[string]any{
		"model":    model,
		"stream":   true,
		"messages": messages,
	}
	// Pass-through: only attach cache affinity when chatIDFor found an anchor.
	// An empty prompt_cache_key would invent a blank cache key on every turn.
	if chatID != "" {
		body["prompt_cache_key"] = chatID
		body["chat_id"] = chatID
	}
	if level != "" && level != "none" {
		body["reasoning_effort"] = level
	}
	if value := rawNumber(req.MaxTokens); value != nil {
		body["max_tokens"] = value
	}
	if req.MaxCompletionTokens != nil {
		if value := rawNumber(req.MaxCompletionTokens); value != nil {
			body["max_tokens"] = value
		}
	}
	if value := rawNumber(req.Temperature); value != nil {
		body["temperature"] = value
	}
	if value := rawNumber(req.TopP); value != nil {
		body["top_p"] = value
	}
	if len(tools) > 0 {
		// Protocol: CodeArts tool turns require tool_stream=true. This builder
		// never reads a client tool_stream, so fill silently (no per-request
		// invent spam). Plain text turns omit the field entirely.
		body["tool_stream"] = true
		body["tools"] = tools
		if choice != "" {
			body["tool_choice"] = choice
		}
	}
	return body, nil
}

// chatIDFor derives a stable upstream chat / prompt-cache id. Prefer the
// gateway conversation key so multi-turn harnesses stay on one cache lane;
// without a session, fall back to a hash of the first user message. The V2
// endpoint does not keep semantic context (the full message list is replayed
// on every turn); the id only drives prompt-cache affinity.
func chatIDFor(accountID, session string, messages []translate.ChatMessage) string {
	if session = strings.TrimSpace(session); session != "" {
		owner := strings.TrimSpace(accountID)
		if owner == "" {
			owner = "codearts"
		}
		sum := sha256.Sum256([]byte("codearts-session|" + owner + "|" + session))
		return hex.EncodeToString(sum[:16])
	}
	for _, message := range messages {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "user") {
			continue
		}
		text := strings.TrimSpace(translate.ContentToString(message.Content))
		if text == "" {
			continue
		}
		sum := sha256.Sum256([]byte("codearts:" + text))
		return hex.EncodeToString(sum[:16])
	}
	return ""
}

// upstreamMessages maps roles and content, dropping incomplete tool pairs.
// Image parts are forwarded as OpenAI image_url parts for vision models; a
// text-only model rejects them with a 400 instead of silently dropping them.
func upstreamMessages(messages []translate.ChatMessage, model string, allowImages bool) ([]map[string]any, error) {
	keepCalls, keepResults := pairedToolMessages(messages)
	out := make([]map[string]any, 0, len(messages))
	for index, message := range messages {
		role := strings.ToLower(strings.TrimSpace(message.Role))
		if role == "developer" {
			role = "system"
		}
		switch role {
		case "system", "user":
			content, err := upstreamContent(message.Content, model, allowImages)
			if err != nil {
				return nil, err
			}
			if content == nil {
				continue
			}
			out = append(out, map[string]any{"role": role, "content": content})
		case "assistant":
			wire := map[string]any{"role": "assistant", "content": translate.ContentToString(message.Content)}
			if strings.TrimSpace(message.ReasoningContent) != "" {
				wire["reasoning_content"] = message.ReasoningContent
			}
			if keepCalls[index] && len(message.ToolCalls) > 0 {
				if calls := decodeToolCalls(message.ToolCalls); len(calls) > 0 {
					wire["tool_calls"] = calls
					if strings.TrimSpace(translate.ContentToString(message.Content)) == "" {
						wire["content"] = nil
					}
				}
			}
			out = append(out, wire)
		case "tool":
			if !keepResults[index] {
				continue
			}
			content := translate.ContentToString(message.Content)
			if strings.TrimSpace(content) == "" {
				content = "(no output)"
			}
			wire := map[string]any{"role": "tool", "content": content, "tool_call_id": message.ToolCallID}
			if strings.TrimSpace(message.Name) != "" {
				wire["name"] = message.Name
			}
			out = append(out, wire)
		}
	}
	return out, nil
}

// upstreamContent keeps the OpenAI content-part shape when an image is
// present. A plain text message stays a string so text-only requests are
// byte-for-byte unchanged.
func upstreamContent(content any, model string, allowImages bool) (any, error) {
	text := translate.ContentToString(content)
	items, isParts := content.([]any)
	if !isParts {
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		return text, nil
	}
	parts := make([]any, 0, len(items))
	for _, item := range items {
		block, ok := item.(map[string]any)
		if !ok {
			continue
		}
		kind := strings.ToLower(strings.TrimSpace(stringValue(block["type"])))
		if kind == "" && block["text"] != nil {
			kind = "text"
		}
		switch kind {
		case "text", "input_text":
			if value, ok := block["text"].(string); ok && value != "" {
				parts = append(parts, map[string]any{"type": "text", "text": value})
			}
		case "image_url", "input_image", "image":
			if !allowImages {
				return nil, &providers.Error{
					Kind:    accounts.KindInvalidRequest,
					Status:  400,
					Message: fmt.Sprintf("codearts model %q does not support image input", model),
				}
			}
			url := imageURLFromPart(block)
			if url == "" {
				return nil, &providers.Error{
					Kind:    accounts.KindInvalidRequest,
					Status:  400,
					Message: "codearts image part is missing a URL",
				}
			}
			parts = append(parts, map[string]any{
				"type": "image_url", "image_url": map[string]any{"url": url},
			})
		}
	}
	if len(parts) == 0 {
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		return text, nil
	}
	if len(parts) == 1 {
		if textPart, ok := parts[0].(map[string]any); ok && textPart["type"] == "text" {
			if value, ok := textPart["text"].(string); ok {
				return value, nil
			}
		}
	}
	return parts, nil
}

func imageURLFromPart(block map[string]any) string {
	for _, key := range []string{"image_url", "image"} {
		if value, ok := block[key]; ok {
			if url := imageURLValue(value); url != "" {
				return url
			}
		}
	}
	if source, ok := block["source"].(map[string]any); ok {
		if data := stringValue(source["data"]); data != "" {
			mime := stringValue(source["media_type"])
			if mime == "" {
				mime = "image/png"
			}
			return "data:" + mime + ";base64," + data
		}
	}
	return stringValue(block["url"])
}

func imageURLValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		return stringValue(typed["url"])
	case map[string]string:
		return strings.TrimSpace(typed["url"])
	default:
		return ""
	}
}

func stringValue(value any) string {
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text)
	}
	return ""
}

// pairedToolMessages keeps an assistant tool_calls block only when every call
// has a matching tool result. CodeArts rejects orphaned tool history with a 400.
func pairedToolMessages(messages []translate.ChatMessage) (map[int]bool, map[int]bool) {
	resultIndex := map[string]int{}
	for index, message := range messages {
		if strings.EqualFold(strings.TrimSpace(message.Role), "tool") && message.ToolCallID != "" {
			resultIndex[message.ToolCallID] = index
		}
	}
	keepCalls := map[int]bool{}
	keepResults := map[int]bool{}
	for index, message := range messages {
		if !strings.EqualFold(strings.TrimSpace(message.Role), "assistant") || len(message.ToolCalls) == 0 {
			continue
		}
		calls := decodeToolCalls(message.ToolCalls)
		if len(calls) == 0 {
			continue
		}
		complete := true
		for _, call := range calls {
			id, _ := call["id"].(string)
			if id == "" {
				complete = false
				break
			}
			if _, ok := resultIndex[id]; !ok {
				complete = false
				break
			}
		}
		if !complete {
			continue
		}
		keepCalls[index] = true
		for _, call := range calls {
			id, _ := call["id"].(string)
			keepResults[resultIndex[id]] = true
		}
	}
	return keepCalls, keepResults
}

// decodeToolCalls normalizes arguments to the string form OpenAI clients send.
func decodeToolCalls(raw json.RawMessage) []map[string]any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var calls []map[string]any
	if err := json.Unmarshal(raw, &calls); err != nil {
		return nil
	}
	out := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		id, _ := call["id"].(string)
		callType, _ := call["type"].(string)
		if callType == "" {
			callType = "function"
		}
		fn, _ := call["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if name == "" {
			continue
		}
		arguments := fn["arguments"]
		wire := map[string]any{
			"id":   id,
			"type": callType,
			"function": map[string]any{
				"name":      name,
				"arguments": rawArguments(arguments),
			},
		}
		out = append(out, wire)
	}
	return out
}

func rawArguments(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return "{}"
	default:
		if raw, err := json.Marshal(typed); err == nil {
			return string(raw)
		}
		return "{}"
	}
}

// nativeTools narrows a named function choice to that one tool and converts the
// choice to the string form CodeArts accepts.
func nativeTools(raw json.RawMessage, choiceRaw json.RawMessage) ([]map[string]any, string, error) {
	var tools []map[string]any
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, "", &providers.Error{Kind: accounts.KindInvalidRequest, Status: 400, Message: "codearts tools must be an array"}
		}
	}
	mode, function := parseToolChoice(choiceRaw)
	if mode == "function" {
		var selected map[string]any
		for _, tool := range tools {
			fn, _ := tool["function"].(map[string]any)
			if name, _ := fn["name"].(string); name == function {
				if selected != nil {
					return nil, "", fmt.Errorf("tool_choice function %q is defined more than once", function)
				}
				selected = tool
			}
		}
		if selected == nil {
			return nil, "", fmt.Errorf("tool_choice function %q is not defined in tools", function)
		}
		tools = []map[string]any{selected}
		mode = "required"
	}
	if len(tools) == 0 {
		return nil, "", nil
	}
	// Pass-through: omit invents nothing (OpenAI default is auto upstream).
	// Malformed present choices are omitted rather than inventing "auto".
	switch mode {
	case "":
		return tools, "", nil
	case "none", "required", "auto":
		return tools, mode, nil
	default:
		return tools, "", nil
	}
}

func parseToolChoice(raw json.RawMessage) (mode, function string) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "none", "required", "auto":
			return strings.ToLower(strings.TrimSpace(text)), ""
		}
		// Pass-through: unrecognized string is not a CodeArts mode; omit
		// rather than inventing "auto".
		return "", ""
	}
	var object struct {
		Type     string `json:"type"`
		Name     string `json:"name"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", ""
	}
	typ := strings.ToLower(strings.TrimSpace(object.Type))
	switch typ {
	case "none", "required", "auto":
		return typ, ""
	case "function":
		name := strings.TrimSpace(object.Function.Name)
		if name == "" {
			name = strings.TrimSpace(object.Name)
		}
		if name == "" {
			// Pass-through: nameless forced choice omits rather than inventing
			// "auto".
			return "", ""
		}
		return "function", name
	default:
		// Malformed / unknown object form: omit.
		return "", ""
	}
}

// rawNumber decodes an optional numeric JSON field without losing precision.
func rawNumber(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil
	}
	switch value.(type) {
	case json.Number:
		return value
	default:
		return nil
	}
}
