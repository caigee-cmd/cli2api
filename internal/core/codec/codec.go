// Package codec decodes public wire formats into ir.Request (D1–D3).
// Implementations are pure functions with no IO. Outbound bodies are never
// re-encoded from IR: the gateway relays the client's raw body (see
// docs/HARNESS_BYPASS.md), so only ingress decoders live here.
package codec

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

// Ingress decodes a public body into IR.
type Ingress func(body []byte) (ir.Request, error)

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
