package qwenwork

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

const defaultMaxInputTokens = 180000

// qwenMaxInputTokens keeps the desktop protocol field. Prefer an explicit
// client MaxInputTokens; otherwise fill the protocol-required window and log.
func qwenMaxInputTokens(req translate.ChatRequest, caps ...providers.ModelCapabilities) int {
	maximum := 0
	if len(caps) > 0 {
		maximum = caps[0].ContextWindow
		for _, candidate := range []int{caps[0].ContextWindowMax, caps[0].PromptMaxTokens, caps[0].PromptMaxTokensMax} {
			if candidate > maximum {
				maximum = candidate
			}
		}
	}
	if requested, ok := rawNumber(req.MaxInputTokens); ok && requested > 0 {
		if maximum > 0 && requested > maximum {
			return maximum
		}
		return requested
	}
	if maximum > 0 {
		return maximum
	}
	policy.LogInvent("qwenwork", "max_input_tokens", "protocol_required", "180000")
	return defaultMaxInputTokens
}

// buildChatBody is the plaintext agent_chat_generation document the QwenWork
// desktop sends. System and developer turns are lifted into "system"; the
// remaining turns go upstream unchanged, so multi-turn history is carried by
// the caller on every request. maxOutput is the catalog output limit (0 when
// unknown); max_tokens never exceeds it. knownCaps is false when the catalog
// entry is missing — is_vl is then omitted rather than invented.
// sessionID pins prompt-cache prefixes across turns; empty mints a one-shot id.
func buildChatBody(req translate.ChatRequest, modelKey string, maxOutput int, caps providers.ModelCapabilities, knownCaps bool, sessionID string) map[string]any {
	var systemParts []string
	messages := make([]map[string]any, 0, len(req.Messages))
	lastUser := ""
	for _, message := range req.Messages {
		if message.Role == "system" || message.Role == "developer" {
			if text := strings.TrimSpace(translate.ContentToString(message.Content)); text != "" {
				systemParts = append(systemParts, text)
			}
			continue
		}
		item := map[string]any{"role": message.Role, "content": normalizeMessageContent(message)}
		if message.Name != "" {
			item["name"] = message.Name
		}
		if message.ToolCallID != "" {
			item["tool_call_id"] = message.ToolCallID
		}
		if len(message.ToolCalls) > 0 {
			item["tool_calls"] = json.RawMessage(message.ToolCalls)
		}
		if message.Role == "user" {
			lastUser = translate.ContentToString(message.Content)
		}
		messages = append(messages, item)
	}
	if len(messages) == 0 {
		messages = []map[string]any{{"role": "user", "content": "ping"}}
	}
	if strings.TrimSpace(lastUser) == "" {
		lastUser = "ping"
	}
	systemText := strings.Join(systemParts, "\n\n")

	parameters := map[string]any{}
	maxTokens := providers.ResolveMaxOutputTokens(req, maxOutput, 0)
	if maxTokens > 0 {
		parameters["max_tokens"] = maxTokens
	}
	copyRaw(parameters, "temperature", req.Temperature)
	copyRaw(parameters, "top_p", req.TopP)
	copyRaw(parameters, "stop", req.Stop)

	// Pass-through: omit tools when the client omitted them, sent null/[],
	// or chose tool_choice=none. Do not invent an empty tools:[] array.
	var tools any
	if strings.Trim(string(bytes.TrimSpace(req.ToolChoice)), `"`) != "none" {
		tools = nonEmptyTools(req.Tools)
	}

	modelConfig := map[string]any{
		"key": modelKey, "display_name": modelKey, "model": "", "format": "openai",
		"api_key": "", "url": "",
		"source": "system", "max_input_tokens": qwenMaxInputTokens(req, caps),
	}
	modelCfgExtra := map[string]any{"key": modelKey}
	// Pass-through: is_reasoning is only set from an explicit client intent.
	// Catalog Reasoning ads must not invent true/false onto omit.
	if flag := qwenIsReasoning(req); flag != nil {
		modelConfig["is_reasoning"] = *flag
		modelCfgExtra["is_reasoning"] = *flag
	}
	// is_vl is a catalog capability (not a client chat param). Omit when the
	// catalog entry is unknown rather than inventing true for every model.
	if knownCaps {
		modelConfig["is_vl"] = caps.Images
	}

	requestID := newID()
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = newID()
	}
	body := map[string]any{
		"request_id":     requestID,
		"request_set_id": requestID,
		"chat_record_id": requestID,
		"session_id":     sid,
		"stream":         true,
		"chat_task":      "FREE_INPUT",
		"chat_context": map[string]any{
			"text":     lastUser,
			"features": []any{},
			"extra": map[string]any{
				"context":         []any{},
				"modelConfig":     modelCfgExtra,
				"originalContent": lastUser,
			},
			"chatPrompt": "",
			"imageUrls":  nil,
		},
		"is_reply":         true,
		"is_retry":         false,
		"source":           1,
		"version":          "3",
		"agent_id":         "agent_common",
		"task_id":          "common",
		"session_type":     businessProduct,
		"aliyun_user_type": "",
		"model_config":     modelConfig,
		"system":           systemText,
		"messages":         messages,
		"parameters":       parameters,
		"business": map[string]any{
			"product": businessProduct, "type": businessType, "version": "1",
			"feature_switches": map[string]any{},
		},
	}
	if tools != nil {
		body["tools"] = tools
	}
	return body
}

// qwenIsReasoning returns a wire flag only when the client sent an explicit
// thinking intent. Nil means omit (pass-through).
func qwenIsReasoning(req translate.ChatRequest) *bool {
	intent := providers.ParseReasoningIntent(req)
	if intent.Level == "" && !intent.Disabled {
		return nil
	}
	on := intent.Level != "" && intent.Level != "none"
	return &on
}

// normalizeMessageContent sends "" instead of null for an assistant turn that
// is pure tool calls; the gateway only pairs the following role:"tool"
// message when content is a string.
func normalizeMessageContent(message translate.ChatMessage) any {
	if len(message.ToolCalls) > 0 && message.Content == nil {
		return ""
	}
	return message.Content
}

func rawNumber(raw json.RawMessage) (int, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var n int
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

func copyRaw(dst map[string]any, key string, raw json.RawMessage) {
	if len(bytes.TrimSpace(raw)) == 0 || string(raw) == "null" {
		return
	}
	dst[key] = json.RawMessage(raw)
}

// nonEmptyTools returns the client tools payload when it declares at least one
// entry. Omitted, null, and empty arrays are treated as absent (pass-through).
func nonEmptyTools(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == "[]" {
		return nil
	}
	return json.RawMessage(raw)
}

// sessionIDFor derives a stable agent_chat session_id for one account/uid and
// gateway conversation. Empty session returns "" so buildChatBody can mint a
// one-shot id for probes.
func sessionIDFor(accountID, uid, session string) string {
	session = strings.TrimSpace(session)
	if session == "" {
		return ""
	}
	owner := strings.TrimSpace(uid)
	if owner == "" {
		owner = strings.TrimSpace(accountID)
	}
	if owner == "" {
		owner = "anon"
	}
	sum := sha256.Sum256([]byte("qwenwork-session|" + owner + "|" + session))
	raw := sum[:16]
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(raw)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}
