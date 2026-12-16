package deveco

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// gatewayOnlyFields are internal ChatRequest members that must not reach the
// DevEco wire. They exist for other providers' reasoning shapes.
var gatewayOnlyFields = []string{
	"is_reasoning", "enable_thinking", "enable_reasoning", "thinking",
	"reasoning_budget_tokens", "context_length", "max_input_tokens", "is_max_mode",
	"parallel_tool_calls",
}

// buildChatBody serializes a translate.ChatRequest into the DevEco chat body
// and applies every DevEco body normalization. It returns the body and the
// reasoning level actually sent upstream (empty when none was included).
func buildChatBody(req translate.ChatRequest, model string, caps providers.ModelCapabilities) (map[string]any, string, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var obj map[string]any
	if err := decoder.Decode(&obj); err != nil {
		return nil, "", err
	}
	for _, key := range gatewayOnlyFields {
		delete(obj, key)
	}
	for key, value := range obj {
		if value == nil {
			delete(obj, key)
		}
	}
	obj["model"] = model
	obj["stream"] = true
	level := normalizeDevecoBody(obj, caps)
	return obj, level, nil
}

// normalizeDevecoBody applies the DevEco chat-completions quirks in place and
// returns the reasoning level that was sent (empty when none).
//
// Order matters: message rewrites first, then the token cap, then the
// thinking channel, then tool_choice (which may narrow tools and must run
// last), mirroring the reference implementation's pipeline.
func normalizeDevecoBody(obj map[string]any, caps providers.ModelCapabilities) string {
	normalizeAssistantThink(obj)
	normalizeDeveloperRole(obj)
	normalizeMaxTokens(obj)
	normalizeOutputLimit(obj, caps)
	level := normalizeReasoningEffort(obj, caps)
	normalizeThinkingSplit(obj)
	normalizeToolChoice(obj)
	return level
}

// normalizeAssistantThink strips a trailing `</think>` scratchpad from an
// assistant message's content (the GLM inline-reasoning leak).
func normalizeAssistantThink(obj map[string]any) {
	messages, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	const closeTag = "</think>"
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		role, _ := message["role"].(string)
		if !strings.EqualFold(role, "assistant") {
			continue
		}
		content, ok := message["content"].(string)
		if !ok {
			continue
		}
		if idx := strings.LastIndex(content, closeTag); idx >= 0 {
			message["content"] = strings.TrimLeft(content[idx+len(closeTag):], " \t\r\n")
		}
	}
}

// normalizeDeveloperRole downgrades the OpenAI developer role to system: the
// DevEco role enum does not contain it.
func normalizeDeveloperRole(obj map[string]any) {
	messages, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	for _, item := range messages {
		message, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if role, _ := message["role"].(string); strings.EqualFold(strings.TrimSpace(role), "developer") {
			message["role"] = "system"
		}
	}
}

// normalizeMaxTokens turns max_completion_tokens into max_tokens: DevEco
// ignores the former and falls back to its own default output cap.
func normalizeMaxTokens(obj map[string]any) {
	raw, present := obj["max_completion_tokens"]
	if !present {
		return
	}
	delete(obj, "max_completion_tokens")
	if n, ok := raw.(json.Number); ok {
		if _, exists := obj["max_tokens"]; !exists {
			obj["max_tokens"] = n
		}
	}
}

// normalizeOutputLimit clamps an explicit max_tokens onto the channel output
// limit the catalog declares for this model.
func normalizeOutputLimit(obj map[string]any, caps providers.ModelCapabilities) {
	capN := caps.MaxOutput
	if capN <= 0 {
		return
	}
	n, ok := numberFrom(obj["max_tokens"])
	if !ok || n <= float64(capN) {
		return
	}
	obj["max_tokens"] = json.Number(intToString(capN))
}

// normalizeReasoningEffort forwards a declared tier, degrades an undeclared
// tier to the nearest lower declared tier (never upward), and lands a level
// below the floor on the lowest declared tier. When the model declares no
// options, a standard-vocabulary value passes through and "none"/"off" is
// expressed as thinking disabled.
func normalizeReasoningEffort(obj map[string]any, caps providers.ModelCapabilities) string {
	raw, present := obj["reasoning_effort"]
	if !present {
		return ""
	}
	value, ok := raw.(string)
	if !ok {
		delete(obj, "reasoning_effort")
		return ""
	}
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		delete(obj, "reasoning_effort")
		return ""
	}
	if len(caps.ReasoningOptions) == 0 {
		if value == "none" || value == "off" {
			delete(obj, "reasoning_effort")
			obj["thinking"] = map[string]any{"type": "disabled"}
			return ""
		}
		if isStandardEffort(value) {
			obj["reasoning_effort"] = value
			return value
		}
		delete(obj, "reasoning_effort")
		return ""
	}
	level := providers.ResolveReasoningLevel(value, caps)
	if level == "" {
		delete(obj, "reasoning_effort")
		return ""
	}
	obj["reasoning_effort"] = level
	return level
}

func isStandardEffort(value string) bool {
	switch value {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

// normalizeThinkingSplit asks DevEco to report GLM reasoning on the
// reasoning_content channel instead of writing it inline into content.
func normalizeThinkingSplit(obj map[string]any) {
	if existing, present := obj["chat_template_kwargs"]; present {
		kwargs, ok := existing.(map[string]any)
		if !ok {
			if existing == nil {
				obj["chat_template_kwargs"] = map[string]any{"enable_thinking": true}
			}
			return
		}
		if _, has := kwargs["enable_thinking"]; has {
			return
		}
		kwargs["enable_thinking"] = true
		return
	}
	obj["chat_template_kwargs"] = map[string]any{"enable_thinking": true}
}

// normalizeToolChoice rewrites the OpenAI object form into DevEco's enum: a
// forced function collapses to "required" + the tools narrowed to that one
// tool; unknown forced tools degrade to "auto".
func normalizeToolChoice(obj map[string]any) {
	choice, present := obj["tool_choice"]
	if !present {
		return
	}
	if _, ok := choice.(string); ok {
		return
	}
	c, ok := choice.(map[string]any)
	if !ok || c == nil {
		delete(obj, "tool_choice")
		return
	}
	if typ, _ := c["type"].(string); typ == "auto" || typ == "none" || typ == "required" {
		obj["tool_choice"] = typ
		return
	}
	name := forcedToolName(c)
	if name != "" {
		if narrowed := narrowTools(obj["tools"], name); narrowed != nil {
			obj["tool_choice"] = "required"
			obj["tools"] = narrowed
			return
		}
		obj["tool_choice"] = "auto"
		return
	}
	obj["tool_choice"] = "auto"
}

func forcedToolName(choice map[string]any) string {
	if fn, ok := choice["function"].(map[string]any); ok {
		if name, _ := fn["name"].(string); name != "" {
			return name
		}
	}
	if name, _ := choice["name"].(string); name != "" {
		return name
	}
	return ""
}

func narrowTools(tools any, name string) []any {
	list, ok := tools.([]any)
	if !ok {
		return nil
	}
	narrowed := make([]any, 0, len(list))
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			continue
		}
		if fnName, _ := fn["name"].(string); fnName == name {
			narrowed = append(narrowed, item)
		}
	}
	if len(narrowed) == 0 {
		return nil
	}
	return narrowed
}

func numberFrom(value any) (float64, bool) {
	switch typed := value.(type) {
	case json.Number:
		f, err := typed.Float64()
		return f, err == nil
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	}
	return 0, false
}

func intToString(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
