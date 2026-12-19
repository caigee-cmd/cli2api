package trae

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// PrepareBody rewrites an OpenAI chat body into Trae llm_utils_chat form.
// fn is the chat scene; empty falls back to Function.
//
// When the caller already holds a decoded map (chatRequest / ChatStreamRaw),
// prefer prepareBodyObj so the path never pays Marshal→Unmarshal just to
// mutate. This []byte entry stays for adapters and tests.
func PrepareBody(src []byte, fn string) []byte {
	if len(src) == 0 {
		return src
	}
	var obj map[string]any
	if err := json.Unmarshal(src, &obj); err != nil {
		return src
	}
	// Always the legacy mutation: adapter shadow/v2 compares against this
	// reference and must not re-enter the engine seam.
	prepareBodyObjLegacy(obj, fn)
	out, err := json.Marshal(obj)
	if err != nil {
		return src
	}
	return out
}

// PrepareBodyObj is the live chat prepare entry (typed wire + raw decode).
// Exported so adapter tests can exercise the engine seam without an import cycle.
func PrepareBodyObj(obj map[string]any, fn string) error {
	return prepareBodyObj(context.Background(), obj, fn)
}

// prepareBodyObj mutates an OpenAI chat map into Trae llm_utils_chat form in
// place. Callers that already have a map (typed wire rebuild or raw decode)
// use this instead of Marshal→PrepareBody→Unmarshal.
//
// When Spec+Hooks is installed, the adapter seam owns the mutation. An
// installed seam that returns false fails closed (no legacy re-apply) and
// returns an error so callers do not send a half-prepared body. Legacy runs
// only when the seam is unset (unit tests without adapters.LoadBuiltins).
func prepareBodyObj(ctx context.Context, obj map[string]any, fn string) error {
	if obj == nil {
		return nil
	}
	if prep := loadEnginePrepare(); prep != nil {
		if !prep(ctx, obj, fn) {
			return fmt.Errorf("trae: Spec+Hooks prepare failed")
		}
		return nil
	}
	prepareBodyObjLegacy(obj, fn)
	return nil
}

// prepareBodyObjLegacy is the fallback mutation when the Spec+Hooks seam is
// unset (tests). Production installs the seam.
func prepareBodyObjLegacy(obj map[string]any, fn string) {
	// Raw Solo path has no typed ChatMessage; fold gateway-only tool_result_*
	// here. Typed chatRequest already called SanitizeChatMessages (idempotent).
	translate.SanitizeOpenAIWireMessages(obj)
	shadow := policy.ShadowInvent()
	var clientOnly []byte
	if shadow {
		// Snapshot before protocol fills so DiffOutboundBodies does not treat
		// always-set stream/function as per-request invent spam.
		clientOnly, _ = json.Marshal(obj)
	}
	policy.ForceStreamTrue("trae", obj)
	if fn == "" {
		fn = Function
	}
	// Scene is catalog/routing protocol, not a client chat param. Always set;
	// only annotate when overriding a different client-supplied function.
	if existing, ok := obj["function"]; ok {
		if s, _ := existing.(string); strings.TrimSpace(s) != "" && s != fn {
			policy.LogInvent("trae", "function", "protocol_override", fn)
		}
	}
	obj["function"] = fn

	if msgs, ok := obj["messages"].([]any); ok {
		for _, mi := range msgs {
			m, ok := mi.(map[string]any)
			if !ok {
				continue
			}
			role, _ := m["role"].(string)
			if strings.EqualFold(role, "assistant") {
				if tcs, ok := m["tool_calls"].([]any); ok {
					kept := make([]any, 0, len(tcs))
					for _, tci := range tcs {
						tc, ok := tci.(map[string]any)
						if !ok {
							continue
						}
						if fn, ok := tc["function"].(map[string]any); ok {
							tc["function_call"] = fn
							delete(tc, "function")
						}
						if fc, ok := tc["function_call"].(map[string]any); ok {
							name, _ := fc["name"].(string)
							if strings.TrimSpace(name) == "" {
								continue
							}
						}
						kept = append(kept, tc)
					}
					if len(kept) == 0 {
						delete(m, "tool_calls")
					} else {
						m["tool_calls"] = kept
					}
				}
			}
			content, present := m["content"]
			if !present || content == nil {
				continue
			}
			if text, ok := content.(string); ok {
				m["content"] = []any{map[string]any{"type": "text", "text": text}}
			}
		}
	}

	model, _ := obj["model"].(string)
	model = strings.TrimSpace(model)
	if model == "" {
		// Protocol: Trae rejects empty config_name; fill the catalog floor and
		// annotate rather than leaving a guaranteed 400.
		model = DefaultModel
		policy.LogInvent("trae", "model", "protocol_required", DefaultModel)
	}
	obj["config_name"] = model
	obj["model"] = model

	NormalizeToolChoice(obj)
	NormalizeTools(obj)
	if shadow {
		if out, err := json.Marshal(obj); err == nil {
			policy.DiffOutboundBodies("trae", out, clientOnly)
		}
	}
}

// chatRequestWireMap copies the OpenAI chat subset into a mutation map without
// Marshal→Unmarshal of ChatRequest. Stream is omitted so ForceStreamTrue can
// fill silently (ChatRequest.Stream collapses omit/false). Reasoning /
// is_max_mode stay on the typed req for applySoloChatFields.
func chatRequestWireMap(req translate.ChatRequest) (map[string]any, error) {
	obj := map[string]any{
		"model":    strings.TrimSpace(req.Model),
		"messages": messagesAsAny(req.Messages),
	}
	putRaw(obj, "max_tokens", req.MaxTokens)
	putRaw(obj, "max_completion_tokens", req.MaxCompletionTokens)
	putRaw(obj, "temperature", req.Temperature)
	putRaw(obj, "top_p", req.TopP)
	putRaw(obj, "top_k", req.TopK)
	putRaw(obj, "stop", req.Stop)
	putRaw(obj, "response_format", req.ResponseFormat)
	if req.ParallelToolCalls != nil {
		obj["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	if err := putDecoded(obj, "tools", req.Tools); err != nil {
		return nil, err
	}
	if err := putDecoded(obj, "tool_choice", req.ToolChoice); err != nil {
		return nil, err
	}
	return obj, nil
}

func putRaw(obj map[string]any, key string, raw json.RawMessage) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return
	}
	if value == nil {
		return
	}
	obj[key] = value
}

func putDecoded(obj map[string]any, key string, raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	if value == nil {
		return nil
	}
	obj[key] = value
	return nil
}

func messagesAsAny(messages []translate.ChatMessage) []any {
	out := make([]any, len(messages))
	for i, msg := range messages {
		m := map[string]any{"role": msg.Role, "content": msg.Content}
		if msg.Name != "" {
			m["name"] = msg.Name
		}
		if msg.ToolCallID != "" {
			m["tool_call_id"] = msg.ToolCallID
		}
		if len(msg.ToolCalls) > 0 && string(msg.ToolCalls) != "null" {
			var calls any
			if json.Unmarshal(msg.ToolCalls, &calls) == nil {
				m["tool_calls"] = calls
			}
		}
		if msg.ReasoningContent != "" {
			m["reasoning_content"] = msg.ReasoningContent
		}
		out[i] = m
	}
	return out
}

func NormalizeToolChoice(obj map[string]any) {
	suppress := func() {
		delete(obj, "tools")
		delete(obj, "functions")
	}
	tc, present := obj["tool_choice"]
	if !present {
		return
	}
	switch v := tc.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), "none") {
			delete(obj, "tool_choice")
			suppress()
		}
	case map[string]any:
		typ, _ := v["type"].(string)
		typ = strings.ToLower(strings.TrimSpace(typ))
		switch typ {
		case "none":
			delete(obj, "tool_choice")
			suppress()
		case "auto", "required":
			obj["tool_choice"] = typ
		case "function":
			name := ""
			if fn, ok := v["function"].(map[string]any); ok {
				name, _ = fn["name"].(string)
			}
			if name == "" {
				name, _ = v["name"].(string)
			}
			// Pass-through: a nameless forced choice omits rather than inventing
			// "auto" (matches nameless tool_call drop elsewhere in this package).
			if name = strings.TrimSpace(name); name != "" {
				obj["tool_choice"] = name
			} else {
				delete(obj, "tool_choice")
			}
		default:
			delete(obj, "tool_choice")
		}
	default:
		delete(obj, "tool_choice")
	}
}

func NormalizeTools(obj map[string]any) {
	raw, present := obj["tools"]
	if !present {
		return
	}
	if raw == nil {
		delete(obj, "tools")
		return
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return
	}
	normalized, err := translate.NormalizeOpenAITools(encoded)
	if err != nil || len(normalized) == 0 {
		delete(obj, "tools")
		delete(obj, "tool_choice")
		return
	}
	var list []any
	if err := json.Unmarshal(normalized, &list); err != nil {
		return
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		t, ok := item.(map[string]any)
		if !ok {
			continue
		}
		fn, ok := t["function"].(map[string]any)
		if !ok {
			continue
		}
		if params, ok := fn["parameters"]; ok {
			switch typed := params.(type) {
			case map[string]any:
				if s, err := json.Marshal(typed); err == nil {
					fn["parameters"] = string(s)
				}
			case string:
				if hardened := translate.HardenToolSchema(json.RawMessage(typed)); len(hardened) > 0 {
					fn["parameters"] = string(hardened)
				}
			}
		}
		out = append(out, t)
	}
	if len(out) == 0 {
		delete(obj, "tools")
		delete(obj, "tool_choice")
		return
	}
	obj["tools"] = out
}
