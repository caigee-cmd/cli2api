package zhipu

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/engine"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// PrepareBody rewrites an OpenAI chat body into Zhipu form for the v2
// Spec+Hooks path (force SSE, developer→system). Typed ChatRequest builds
// still use buildChatBody; this []byte entry is for adapters/shadow.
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
	policy.ForceStreamTrue("zhipu", obj)
	rewriteDeveloperRolesWire(obj)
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

// zhipuChatWire is the OpenAI chat-completions subset Zhipu accepts.
// Gateway-only ChatRequest members are never copied, so this path stays one
// Marshal (no Marshal→map→delete→Marshal).
type zhipuChatWire struct {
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
	ReasoningEffort     string                  `json:"reasoning_effort,omitempty"`
}

// buildChatBody serializes the internal chat request for Zhipu's OpenAI-
// compatible endpoint. Developer roles become system, because Zhipu rejects
// the OpenAI developer role. GLM reasoning_effort is rewritten onto the
// model's accepted scale.
func buildChatBody(req translate.ChatRequest, model string, level string, ceiling int) ([]byte, error) {
	// Typed sanitize + developer rewrite; one marshal — no map round-trip.
	req.Messages = translate.SanitizeChatMessages(req.Messages)
	rewriteDeveloperRoles(req.Messages)
	wire := zhipuChatWire{
		Model:               model,
		Messages:            req.Messages,
		Stream:              true, // ChatRequest.Stream collapses omit/false; force SSE.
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
	// "none" is omitted: Zhipu does not document a disable switch, and sending
	// one would invent a level the catalog does not declare.
	if isGLMModel(model) && level != "" && level != "none" {
		wire.ReasoningEffort = zhipuEffort(model, level)
	}
	out, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func applyEnginePrepare(ctx context.Context, payload []byte) []byte {
	return engine.MaybePrepareJSON(ctx, "zhipu", payload, func(m map[string]any) bool {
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

func rewriteDeveloperRoles(messages []translate.ChatMessage) {
	for i := range messages {
		if strings.EqualFold(strings.TrimSpace(messages[i].Role), "developer") {
			messages[i].Role = "system"
		}
	}
}

// zhipuEffort maps the gateway vocabulary onto what GLM actually accepts.
// glm-5.3 keeps low; every earlier glm-* model only accepts high and max.
func zhipuEffort(model, level string) string {
	switch providers.NormalizeReasoningLevel(level) {
	case "max", "xhigh":
		return "max"
	case "low":
		if isGLM53(model) {
			return "low"
		}
		return "high"
	default:
		return "high"
	}
}

func isGLMModel(model string) bool {
	return strings.HasPrefix(canonicalModel(model), "glm-")
}

func isGLM53(model string) bool {
	id := canonicalModel(model)
	return id == "glm-5.3" || strings.HasPrefix(id, "glm-5.3-")
}

func canonicalModel(model string) string {
	id := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	return id
}

// reasoningCaps declares the levels this adapter will send. The catalog does
// not publish them, so only ids this package rewrites get options. glm-5.3
// accepts low; older glm-* models accept high and max.
func reasoningCaps(model string) providers.ModelCapabilities {
	if !isGLMModel(model) {
		return providers.ModelCapabilities{Tools: true}
	}
	options := []string{"high", "max"}
	if isGLM53(model) {
		options = []string{"low", "high", "max"}
	}
	return providers.ModelCapabilities{
		Tools:              true,
		Reasoning:          true,
		ReasoningOptions:   options,
		ReasoningDefault:   "high",
		ReasoningType:      "effort",
		CanDisableThinking: false,
	}
}
