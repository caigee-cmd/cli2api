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
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	if model != "" {
		body["model"] = model
	}
	body["stream"] = stream
	if messages, ok := body["messages"].([]any); ok {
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
	}
	return json.Marshal(body)
}
