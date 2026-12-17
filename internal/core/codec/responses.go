package codec

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

// DecodeResponses ingress for OpenAI Responses API.
func DecodeResponses(body []byte) (ir.Request, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return ir.Request{}, err
	}
	req := ir.Request{Protocol: "responses", RawBody: append(json.RawMessage(nil), body...), Extras: ir.VendorExtras{}}
	if m, ok := raw["model"]; ok {
		_ = json.Unmarshal(m, &req.Params.Model)
	}
	if inp, ok := raw["input"]; ok {
		req.Params.Messages = inp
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

// EncodeResponses Identity returns RawBody when present.
func EncodeResponses(req ir.Request, tier Tier) ([]byte, error) {
	if tier == TierIdentity && len(req.RawBody) > 0 {
		return req.RawBody, nil
	}
	out := map[string]any{"model": req.Params.Model}
	if len(req.Params.Messages) > 0 {
		var inp any
		_ = json.Unmarshal(req.Params.Messages, &inp)
		out["input"] = inp
	}
	if req.Params.Stream.Present {
		out["stream"] = req.Params.Stream.Value
	}
	return json.Marshal(out)
}
