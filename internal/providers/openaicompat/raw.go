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

// PrepareChatBody sanitizes an OpenAI chat body, rewrites model/stream, and
// optionally drops system/developer messages for account DropSystemPrompt.
// Pass-through: JSON null sampling members and gateway-only keys are omitted
// rather than forwarded.
func PrepareChatBody(raw json.RawMessage, model string, stream bool, dropSystem bool) ([]byte, error) {
	raw, _ = translate.SanitizeOpenAIChatBody(raw)
	body, err := translate.RewriteOpenAIChatBody(raw, model, stream)
	if err != nil {
		return nil, err
	}
	if dropSystem {
		body, err = DropSystemPrompt(body)
		if err != nil {
			return nil, err
		}
	}
	return stripPassThroughNoise(body)
}

// DropSystemPrompt removes system and developer messages from an OpenAI chat
// body while preserving every other top-level member. When nothing is dropped
// the original bytes are returned so a no-op account flag skips remarsal.
func DropSystemPrompt(raw []byte) ([]byte, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	messagesRaw, ok := envelope["messages"]
	if !ok || len(messagesRaw) == 0 {
		return raw, nil
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(messagesRaw, &messages); err != nil {
		return nil, err
	}
	kept := make([]json.RawMessage, 0, len(messages))
	for _, item := range messages {
		var probe struct {
			Role string `json:"role"`
		}
		if json.Unmarshal(item, &probe) == nil {
			role := strings.ToLower(strings.TrimSpace(probe.Role))
			if role == "system" || role == "developer" {
				continue
			}
		}
		kept = append(kept, item)
	}
	if len(kept) == len(messages) {
		return raw, nil
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	envelope["messages"] = encoded
	return json.Marshal(envelope)
}

// stripPassThroughNoise drops gateway-only keys and top-level JSON nulls so a
// native relay does not invent or forward omitempty-null sampling fields.
func stripPassThroughNoise(raw []byte) ([]byte, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	changed := false
	for _, key := range gatewayOnlyChatKeys {
		if _, ok := envelope[key]; ok {
			delete(envelope, key)
			changed = true
		}
	}
	for key, value := range envelope {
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
