package kimi

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// kimiChatWire is the OpenAI chat-completions subset Kimi accepts, plus the
// top-level thinking object. Gateway-only ChatRequest members are never
// copied, so the structured path stays one Marshal (no Marshal→map→Marshal).
type kimiChatWire struct {
	Model               string                  `json:"model"`
	Messages            []translate.ChatMessage `json:"messages"`
	Stream              bool                    `json:"stream"`
	StreamOptions       map[string]any          `json:"stream_options"`
	MaxCompletionTokens json.RawMessage         `json:"max_completion_tokens,omitempty"`
	Temperature         json.RawMessage         `json:"temperature,omitempty"`
	TopP                json.RawMessage         `json:"top_p,omitempty"`
	Stop                json.RawMessage         `json:"stop,omitempty"`
	ParallelToolCalls   *bool                   `json:"parallel_tool_calls,omitempty"`
	ResponseFormat      json.RawMessage         `json:"response_format,omitempty"`
	Tools               json.RawMessage         `json:"tools,omitempty"`
	ToolChoice          json.RawMessage         `json:"tool_choice,omitempty"`
	Thinking            map[string]any          `json:"thinking,omitempty"`
}

// buildChatBody serializes the internal chat request for the managed
// Chat Completions endpoint. The gateway request is already an OpenAI body, so
// the adapter only applies Kimi's deviations from plain OpenAI:
//
//   - `thinking` is a top-level object, not `reasoning_effort`;
//   - `max_tokens` is not accepted, only `max_completion_tokens`;
//   - `temperature` only accepts 0.6 (thinking off) or 1.0 (thinking on);
//   - the `developer` role is not accepted;
//   - `stream_options.include_usage` is required or usage never arrives;
//   - tool-call ids are capped at 64 characters.
func buildChatBody(req translate.ChatRequest, model string, caps providers.ModelCapabilities, level string) ([]byte, error) {
	// Typed sanitize + message rewrites; one marshal — map path stays only for
	// forceKimiStream (native/raw) and the unit test that covers protocol_override.
	req.Messages = translate.SanitizeChatMessages(req.Messages)
	rewriteDeveloperRoles(req.Messages)
	sanitizeToolCallIDs(req.Messages)

	wire := kimiChatWire{
		Model:             model,
		Messages:          req.Messages,
		Stream:            true, // ChatRequest.Stream collapses omit/false; force SSE.
		StreamOptions:     map[string]any{"include_usage": true},
		Temperature:       wireTemperature(req.Temperature, caps, level),
		TopP:              wireRaw(req.TopP),
		Stop:              wireRaw(req.Stop),
		ParallelToolCalls: req.ParallelToolCalls,
		ResponseFormat:    wireRaw(req.ResponseFormat),
		Tools:             wireRaw(req.Tools),
		ToolChoice:        wireRaw(req.ToolChoice),
		Thinking:          thinkingObject(caps, level),
	}
	wire.MaxCompletionTokens = wireTokenLimit(req)
	out, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	// Zero-cost on ENGINE=legacy; shadow|v2 re-applies Spec+Hooks prepare.
	return out, nil
}

func applyEnginePrepare(ctx context.Context, payload []byte) []byte {
	return engine.MaybePrepareJSON(ctx, "kimi", payload, func(m map[string]any) bool {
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

// wireTokenLimit keeps the single cap Kimi accepts. `max_completion_tokens`
// wins when both are present, matching the CLI.
func wireTokenLimit(req translate.ChatRequest) json.RawMessage {
	if raw := wireRaw(req.MaxCompletionTokens); len(raw) > 0 {
		return raw
	}
	return wireRaw(req.MaxTokens)
}

func rewriteDeveloperRoles(messages []translate.ChatMessage) {
	for i := range messages {
		if strings.EqualFold(strings.TrimSpace(messages[i].Role), "developer") {
			messages[i].Role = "system"
		}
	}
}

// thinkingObject writes Kimi's `thinking` object. `none` is only sent as
// `disabled` for models that declare a switch; always-thinking models must
// never receive a disable request. Models without declared reasoning send no
// thinking object at all.
func thinkingObject(caps providers.ModelCapabilities, level string) map[string]any {
	if len(caps.ReasoningOptions) == 0 {
		return nil
	}
	// Pass-through: omit thinking when the client sent no effort and the model
	// is not onlyReasoning-locked (resolveLevel already applied that lock).
	if strings.TrimSpace(level) == "" {
		return nil
	}
	if level == "none" {
		if caps.CanDisableThinking {
			return map[string]any{"type": "disabled"}
		}
		return nil
	}
	thinking := map[string]any{"type": "enabled"}
	if effort := providers.NormalizeReasoningLevel(level); effort != "" && effort != "none" {
		thinking["effort"] = effort
	}
	return thinking
}

// wireTemperature drops a temperature Kimi would reject. The upstream only
// accepts 1.0 while thinking is on and 0.6 while it is off; any other value must
// be omitted rather than clamped, so the caller's intent is never silently
// rewritten into a different sampling regime.
func wireTemperature(raw json.RawMessage, caps providers.ModelCapabilities, level string) json.RawMessage {
	raw = wireRaw(raw)
	if len(raw) == 0 {
		return nil
	}
	text := strings.TrimSpace(rawText(raw))
	if text == "" {
		return nil
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil
	}
	allowed := 0.6
	if thinkingEnabled(caps, level) {
		allowed = 1.0
	}
	if value != allowed {
		return nil
	}
	return raw
}

func thinkingEnabled(caps providers.ModelCapabilities, level string) bool {
	if len(caps.ReasoningOptions) == 0 {
		return false
	}
	if level == "" || level == "none" {
		return false
	}
	return true
}

// sanitizeToolCallIDs caps tool-call ids at 64 characters, the limit the Kimi
// endpoint enforces, on both the calls and the tool results that reference them.
// The mapping is applied consistently so a tool result keeps pointing at the
// call it answers.
func sanitizeToolCallIDs(messages []translate.ChatMessage) {
	remap := map[string]string{}
	for i := range messages {
		if len(messages[i].ToolCalls) == 0 {
			continue
		}
		var calls []map[string]any
		if json.Unmarshal(messages[i].ToolCalls, &calls) != nil || len(calls) == 0 {
			continue
		}
		changed := false
		for _, call := range calls {
			id, _ := call["id"].(string)
			if id == "" {
				continue
			}
			safe := toolCallID(id)
			if safe != id {
				remap[id] = safe
				call["id"] = safe
				changed = true
			}
		}
		if !changed {
			continue
		}
		encoded, err := json.Marshal(calls)
		if err != nil {
			continue
		}
		messages[i].ToolCalls = encoded
	}
	if len(remap) == 0 {
		return
	}
	for i := range messages {
		if safe, ok := remap[messages[i].ToolCallID]; ok {
			messages[i].ToolCallID = safe
		}
	}
}

func toolCallID(id string) string {
	if len(id) <= 64 {
		return id
	}
	return id[:64]
}

// PrepareBody rewrites an OpenAI chat body into Kimi form for the v2
// Spec+Hooks path. Typed ChatRequest builds still use buildChatBody.
func PrepareBody(src []byte) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	// Legacy reference for adapter shadow/v2 — do not re-enter the engine seam.
	prepareBodyObjLegacy(obj)
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

// PrepareBodyObj is the live map prepare entry (exported for adapter tests).
func PrepareBodyObj(obj map[string]any) {
	prepareBodyObj(context.Background(), obj)
}

func prepareBodyObj(ctx context.Context, obj map[string]any) {
	if obj == nil {
		return
	}
	if fn := loadEnginePrepare(); fn != nil && fn(ctx, obj) {
		return
	}
	prepareBodyObjLegacy(obj)
}

func prepareBodyObjLegacy(obj map[string]any) {
	translate.SanitizeOpenAIWireMessages(obj)
	rewriteDeveloperRolesWire(obj)
	sanitizeToolCallIDsWire(obj)
	forceKimiStream(obj)
}

func rewriteDeveloperRolesWire(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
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

// SanitizeToolCallIDsWire caps tool-call ids on a decoded OpenAI chat map.
// Exported for Spec+Hooks transforms.
func SanitizeToolCallIDsWire(obj map[string]any) {
	sanitizeToolCallIDsWire(obj)
}

func sanitizeToolCallIDsWire(obj map[string]any) {
	msgs, ok := obj["messages"].([]any)
	if !ok {
		return
	}
	remap := map[string]string{}
	for _, mi := range msgs {
		m, ok := mi.(map[string]any)
		if !ok {
			continue
		}
		calls, ok := m["tool_calls"].([]any)
		if !ok {
			continue
		}
		for _, ci := range calls {
			call, ok := ci.(map[string]any)
			if !ok {
				continue
			}
			id, _ := call["id"].(string)
			if id == "" {
				continue
			}
			safe := toolCallID(id)
			if safe != id {
				remap[id] = safe
				call["id"] = safe
			}
		}
	}
	if len(remap) == 0 {
		return
	}
	for _, mi := range msgs {
		m, ok := mi.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := m["tool_call_id"].(string); id != "" {
			if safe, ok := remap[id]; ok {
				m["tool_call_id"] = safe
			}
		}
	}
}

// forceKimiStream invents the streaming envelope Kimi requires for usage and
// tool accounting on a raw/map body. Omit fills silently; only an explicit
// non-true value logs protocol_override.
func forceKimiStream(obj map[string]any) {
	if v, ok := obj["stream"]; ok && v != true {
		policy.LogInvent("kimi", "stream", "protocol_override", "true")
	}
	obj["stream"] = true
	if opts, ok := obj["stream_options"].(map[string]any); ok {
		if v, has := opts["include_usage"]; has && v != true {
			policy.LogInvent("kimi", "stream_options.include_usage", "protocol_override", "true")
		}
	}
	obj["stream_options"] = map[string]any{"include_usage": true}
}

func rawText(value any) string {
	switch typed := value.(type) {
	case json.RawMessage:
		text := strings.TrimSpace(string(typed))
		if strings.HasPrefix(text, `"`) {
			var s string
			if json.Unmarshal(typed, &s) == nil {
				return s
			}
		}
		return text
	case json.Number:
		return typed.String()
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return ""
	}
}
