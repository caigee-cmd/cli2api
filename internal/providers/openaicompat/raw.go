// Package openaicompat holds shared helpers for OpenAI chat-completions native
// relays across personal-account adapters.
package openaicompat

import (
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// PrepareChatBody sanitizes an OpenAI chat body, rewrites model/stream, and
// optionally drops system/developer messages for account DropSystemPrompt.
func PrepareChatBody(raw json.RawMessage, model string, stream bool, dropSystem bool) ([]byte, error) {
	raw, _ = translate.SanitizeOpenAIChatBody(raw)
	body, err := translate.RewriteOpenAIChatBody(raw, model, stream)
	if err != nil {
		return nil, err
	}
	if !dropSystem {
		return body, nil
	}
	return DropSystemPrompt(body)
}

// DropSystemPrompt removes system and developer messages from an OpenAI chat
// body while preserving every other top-level member.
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
	encoded, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	envelope["messages"] = encoded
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
