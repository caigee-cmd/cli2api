// Package codec converts between public wire formats and ir.Request (D1–D3).
// Implementations are pure functions with no IO.
package codec

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

// Tier is the conversion fidelity.
type Tier int

const (
	TierIdentity  Tier = iota // byte-preserving when dialects match
	TierRaw                   // envelope remap, preserve vendor extras
	TierTranslate             // full semantic translate
)

// Ingress decodes a public body into IR.
type Ingress func(body []byte) (ir.Request, error)

// Egress encodes IR into an upstream body at the given tier.
type Egress func(req ir.Request, tier Tier) ([]byte, error)

// chatKnown are OpenAI chat keys that map onto ir.ClientParams. Everything
// else is preserved in Extras for Identity/Raw tiers.
var chatKnown = map[string]struct{}{
	"model": {}, "messages": {}, "stream": {},
	"max_tokens": {}, "max_completion_tokens": {}, "max_input_tokens": {},
	"temperature": {}, "top_p": {}, "top_k": {}, "stop": {},
	"tools": {}, "tool_choice": {},
	"reasoning_effort": {}, "reasoning_budget_tokens": {},
	"response_format": {}, "parallel_tool_calls": {},
}

// DecodeChat is the OpenAI chat ingress into IR (W3–W6).
func DecodeChat(body []byte) (ir.Request, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return ir.Request{}, err
	}
	req := ir.Request{
		Protocol: "chat",
		RawBody:  append(json.RawMessage(nil), body...),
		Extras:   ir.VendorExtras{},
	}
	if m, ok := raw["model"]; ok {
		_ = json.Unmarshal(m, &req.Params.Model)
	}
	if msg, ok := raw["messages"]; ok {
		req.Params.Messages = msg
	}
	decodeBoolOpt(raw, "stream", &req.Params.Stream, &req.Params.Presence.Stream)
	decodeRawOpt(raw, "max_tokens", &req.Params.MaxTokens, &req.Params.Presence.MaxTokens)
	decodeRawOpt(raw, "max_completion_tokens", &req.Params.MaxCompletionTokens, &req.Params.Presence.MaxCompletion)
	decodeRawOpt(raw, "max_input_tokens", &req.Params.MaxInputTokens, &req.Params.Presence.MaxInputTokens)
	decodeRawOpt(raw, "temperature", &req.Params.Temperature, &req.Params.Presence.Temperature)
	decodeRawOpt(raw, "top_p", &req.Params.TopP, &req.Params.Presence.TopP)
	decodeRawOpt(raw, "top_k", &req.Params.TopK, nil)
	decodeRawOpt(raw, "stop", &req.Params.Stop, nil)
	decodeRawOpt(raw, "tools", &req.Params.Tools, nil)
	decodeRawOpt(raw, "tool_choice", &req.Params.ToolChoice, &req.Params.Presence.ToolChoice)
	decodeStringOpt(raw, "reasoning_effort", &req.Params.ReasoningEffort, &req.Params.Presence.ReasoningEffort)
	decodeRawOpt(raw, "reasoning_budget_tokens", &req.Params.ReasoningBudgetTokens, nil)
	decodeRawOpt(raw, "response_format", &req.Params.ResponseFormat, nil)
	decodeBoolOpt(raw, "parallel_tool_calls", &req.Params.ParallelToolCalls, nil)
	for k, v := range raw {
		if _, ok := chatKnown[k]; !ok {
			req.Extras[k] = v
		}
	}
	return req, nil
}

func decodeRawOpt(raw map[string]json.RawMessage, key string, dst *ir.Opt[json.RawMessage], presence *bool) {
	v, ok := raw[key]
	if !ok {
		return
	}
	dst.Set(v)
	if presence != nil {
		*presence = true
	}
}

func decodeBoolOpt(raw map[string]json.RawMessage, key string, dst *ir.Opt[bool], presence *bool) {
	v, ok := raw[key]
	if !ok {
		return
	}
	var b bool
	if json.Unmarshal(v, &b) != nil {
		return
	}
	dst.Set(b)
	if presence != nil {
		*presence = true
	}
}

func decodeStringOpt(raw map[string]json.RawMessage, key string, dst *ir.Opt[string], presence *bool) {
	v, ok := raw[key]
	if !ok {
		return
	}
	var s string
	if json.Unmarshal(v, &s) != nil {
		return
	}
	dst.Set(s)
	if presence != nil {
		*presence = true
	}
}

// EncodeChat Identity returns RawBody when present; otherwise rebuilds from ClientParams only.
func EncodeChat(req ir.Request, tier Tier) ([]byte, error) {
	if tier == TierIdentity && len(req.RawBody) > 0 {
		return req.RawBody, nil
	}
	out := map[string]any{}
	if req.Params.Model != "" {
		out["model"] = req.Params.Model
	}
	putRawJSON(out, "messages", req.Params.Messages)
	if req.Params.Stream.Present {
		out["stream"] = req.Params.Stream.Value
	}
	putOptRaw(out, "max_tokens", req.Params.MaxTokens)
	putOptRaw(out, "max_completion_tokens", req.Params.MaxCompletionTokens)
	putOptRaw(out, "max_input_tokens", req.Params.MaxInputTokens)
	putOptRaw(out, "temperature", req.Params.Temperature)
	putOptRaw(out, "top_p", req.Params.TopP)
	putOptRaw(out, "top_k", req.Params.TopK)
	putOptRaw(out, "stop", req.Params.Stop)
	putOptRaw(out, "tools", req.Params.Tools)
	putOptRaw(out, "tool_choice", req.Params.ToolChoice)
	if req.Params.ReasoningEffort.Present {
		out["reasoning_effort"] = req.Params.ReasoningEffort.Value
	}
	putOptRaw(out, "reasoning_budget_tokens", req.Params.ReasoningBudgetTokens)
	putOptRaw(out, "response_format", req.Params.ResponseFormat)
	if req.Params.ParallelToolCalls.Present {
		out["parallel_tool_calls"] = req.Params.ParallelToolCalls.Value
	}
	if tier == TierRaw || tier == TierIdentity {
		for k, v := range req.Extras {
			var decoded any
			if json.Unmarshal(v, &decoded) == nil {
				out[k] = decoded
			}
		}
	}
	return json.Marshal(out)
}

func putRawJSON(out map[string]any, key string, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return
	}
	out[key] = v
}

func putOptRaw(out map[string]any, key string, opt ir.Opt[json.RawMessage]) {
	if !opt.Present {
		return
	}
	putRawJSON(out, key, opt.Value)
}
