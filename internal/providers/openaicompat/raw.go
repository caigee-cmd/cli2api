// Package openaicompat holds shared helpers for OpenAI chat-completions native
// relays across personal-account adapters.
package openaicompat

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// gatewayOnlyChatKeys are console/prepare fields that must not reach an OpenAI
// chat upstream. Structured builders already delete them; the native raw path
// used to forward them when a client (or ChatRequest marshal) included them.
var gatewayOnlyChatKeys = []string{
	"is_reasoning", "enable_thinking", "enable_reasoning", "thinking",
	"reasoning_budget_tokens", "context_length", "max_input_tokens", "is_max_mode",
	"top_k",
}

// PrepareChatBody sanitizes an OpenAI chat body and rewrites model/stream.
// Caller/harness system prompts always pass through. Pass-through: JSON null
// sampling members and gateway-only keys are omitted rather than forwarded.
func PrepareChatBody(raw json.RawMessage, model string, stream bool) ([]byte, error) {
	return PrepareChatBodyWithCeiling(raw, model, stream, 0)
}

// PrepareChatBodyWithCeiling also bounds the client's token members by the
// model's declared ceiling, so a native relay enforces the same limit the
// typed builder does. A zero ceiling declares nothing and clamps nothing.
func PrepareChatBodyWithCeiling(raw json.RawMessage, model string, stream bool, ceiling int) ([]byte, error) {
	raw, _ = translate.SanitizeOpenAIChatBody(raw)
	body, err := translate.RewriteOpenAIChatBody(raw, model, stream)
	if err != nil {
		return nil, err
	}
	return stripPassThroughNoise(body, ceiling)
}

// tokenLimitKeys are the chat members that carry an output limit.
var tokenLimitKeys = []string{"max_tokens", "max_completion_tokens"}

// nullStrippableChatKeys are optional OpenAI chat request members that a
// typed builder may serialize as JSON null when unset. Only these known
// members are dropped; unknown top-level members are preserved even when
// their value is null.
var nullStrippableChatKeys = map[string]struct{}{
	"temperature": {}, "top_p": {}, "top_k": {},
	"max_tokens": {}, "max_completion_tokens": {},
	"presence_penalty": {}, "frequency_penalty": {},
	"stop": {}, "seed": {}, "logprobs": {}, "top_logprobs": {}, "n": {},
	"user": {}, "response_format": {}, "tool_choice": {},
	"functions": {}, "function_call": {}, "stream_options": {},
	"reasoning_effort": {}, "reasoning": {}, "verbosity": {},
	"service_tier": {}, "parallel_tool_calls": {},
}

// stripPassThroughNoise drops gateway-only keys and known optional chat
// members whose value is JSON null, so a native relay does not invent or
// forward omitempty-null sampling fields. Unknown members survive untouched.
func stripPassThroughNoise(raw []byte, ceiling int) ([]byte, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	changed := false
	for _, key := range tokenLimitKeys {
		value, ok := envelope[key]
		if !ok || ceiling <= 0 {
			continue
		}
		var number int
		if err := json.Unmarshal(value, &number); err != nil || number <= ceiling {
			continue
		}
		clamped, err := json.Marshal(ceiling)
		if err != nil {
			continue
		}
		envelope[key] = clamped
		changed = true
	}
	for _, key := range gatewayOnlyChatKeys {
		if _, ok := envelope[key]; ok {
			delete(envelope, key)
			changed = true
		}
	}
	for key, value := range envelope {
		if _, ok := nullStrippableChatKeys[key]; !ok {
			continue
		}
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			delete(envelope, key)
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	return json.Marshal(envelope)
}

// ResolveModel picks the upstream model: options override first, then the
// trimmed request model after stripping known provider prefixes.
func ResolveModel(optionsModel, requestModel string, prefixes ...string) string {
	model := strings.TrimSpace(optionsModel)
	if model == "" {
		model = strings.TrimSpace(requestModel)
	}
	for _, prefix := range prefixes {
		prefix = strings.TrimSpace(prefix)
		if prefix == "" {
			continue
		}
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if strings.HasPrefix(strings.ToLower(model), strings.ToLower(prefix)) {
			model = strings.TrimSpace(model[len(prefix):])
		}
	}
	return strings.TrimSpace(model)
}
