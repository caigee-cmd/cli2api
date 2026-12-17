package codec

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

// DecodeMessages ingress for Anthropic Messages API.
func DecodeMessages(body []byte) (ir.Request, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return ir.Request{}, err
	}
	req := ir.Request{Protocol: "messages", RawBody: append(json.RawMessage(nil), body...), Extras: ir.VendorExtras{}}
	if m, ok := raw["model"]; ok {
		_ = json.Unmarshal(m, &req.Params.Model)
	}
	if msg, ok := raw["messages"]; ok {
		req.Params.Messages = msg
	}
	if mt, ok := raw["max_tokens"]; ok {
		req.Params.MaxTokens.Set(mt)
		req.Params.Presence.MaxTokens = true
	}
	if s, ok := raw["stream"]; ok {
		var v bool
		if json.Unmarshal(s, &v) == nil {
			req.Params.Stream.Set(v)
			req.Params.Presence.Stream = true
		}
	}
	return req, nil
}

// EncodeMessages Identity returns RawBody when present.
func EncodeMessages(req ir.Request, tier Tier) ([]byte, error) {
	if tier == TierIdentity && len(req.RawBody) > 0 {
		return req.RawBody, nil
	}
	out := map[string]any{"model": req.Params.Model}
	if len(req.Params.Messages) > 0 {
		var msgs any
		_ = json.Unmarshal(req.Params.Messages, &msgs)
		out["messages"] = msgs
	}
	if req.Params.MaxTokens.Present {
		var v any
		_ = json.Unmarshal(req.Params.MaxTokens.Value, &v)
		out["max_tokens"] = v
	}
	if req.Params.Stream.Present {
		out["stream"] = req.Params.Stream.Value
	}
	return json.Marshal(out)
}
