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

// DecodeChat is a minimal OpenAI chat ingress (W3–W6 expands).
func DecodeChat(body []byte) (ir.Request, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return ir.Request{}, err
	}
	req := ir.Request{Protocol: "chat", RawBody: append(json.RawMessage(nil), body...), Extras: ir.VendorExtras{}}
	if m, ok := raw["model"]; ok {
		_ = json.Unmarshal(m, &req.Params.Model)
	}
	if msg, ok := raw["messages"]; ok {
		req.Params.Messages = msg
	}
	if s, ok := raw["stream"]; ok {
		var v bool
		if json.Unmarshal(s, &v) == nil {
			req.Params.Stream.Set(v)
			req.Params.Presence.Stream = true
		}
	}
	if mt, ok := raw["max_tokens"]; ok {
		req.Params.MaxTokens.Set(mt)
		req.Params.Presence.MaxTokens = true
	}
	if re, ok := raw["reasoning_effort"]; ok {
		var s string
		if json.Unmarshal(re, &s) == nil {
			req.Params.ReasoningEffort.Set(s)
			req.Params.Presence.ReasoningEffort = true
		}
	}
	known := map[string]struct{}{
		"model": {}, "messages": {}, "stream": {}, "max_tokens": {}, "max_completion_tokens": {},
		"temperature": {}, "top_p": {}, "tools": {}, "tool_choice": {}, "reasoning_effort": {},
	}
	for k, v := range raw {
		if _, ok := known[k]; !ok {
			req.Extras[k] = v
		}
	}
	return req, nil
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
	if len(req.Params.Messages) > 0 {
		var msgs any
		_ = json.Unmarshal(req.Params.Messages, &msgs)
		out["messages"] = msgs
	}
	if req.Params.Stream.Present {
		out["stream"] = req.Params.Stream.Value
	}
	if req.Params.MaxTokens.Present {
		var v any
		_ = json.Unmarshal(req.Params.MaxTokens.Value, &v)
		out["max_tokens"] = v
	}
	if req.Params.ReasoningEffort.Present {
		out["reasoning_effort"] = req.Params.ReasoningEffort.Value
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
