package codec

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

var responsesKnown = map[string]struct{}{
	"model": {}, "input": {}, "stream": {},
	"max_output_tokens": {}, "tools": {}, "tool_choice": {},
	"top_p": {}, "parallel_tool_calls": {},
}

// DecodeResponses ingress for OpenAI Responses API.
func DecodeResponses(body []byte) (ir.Request, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return ir.Request{}, err
	}
	req := ir.Request{
		Protocol: "responses",
		RawBody:  append(json.RawMessage(nil), body...),
		Extras:   ir.VendorExtras{},
	}
	if m, ok := raw["model"]; ok {
		_ = json.Unmarshal(m, &req.Params.Model)
	}
	if inp, ok := raw["input"]; ok {
		req.Params.Messages = inp
	}
	decodeBoolOpt(raw, "stream", &req.Params.Stream, &req.Params.Presence.Stream)
	decodeRawOpt(raw, "max_output_tokens", &req.Params.MaxTokens, &req.Params.Presence.MaxTokens)
	decodeRawOpt(raw, "tools", &req.Params.Tools, nil)
	decodeRawOpt(raw, "tool_choice", &req.Params.ToolChoice, &req.Params.Presence.ToolChoice)
	decodeRawOpt(raw, "top_p", &req.Params.TopP, &req.Params.Presence.TopP)
	decodeBoolOpt(raw, "parallel_tool_calls", &req.Params.ParallelToolCalls, nil)
	for k, v := range raw {
		if _, ok := responsesKnown[k]; !ok {
			req.Extras[k] = v
		}
	}
	return req, nil
}

// EncodeResponses Identity returns RawBody when present.
func EncodeResponses(req ir.Request, tier Tier) ([]byte, error) {
	if tier == TierIdentity && len(req.RawBody) > 0 {
		return req.RawBody, nil
	}
	out := map[string]any{}
	if req.Params.Model != "" {
		out["model"] = req.Params.Model
	}
	if len(req.Params.Messages) > 0 {
		var inp any
		_ = json.Unmarshal(req.Params.Messages, &inp)
		out["input"] = inp
	}
	if req.Params.Stream.Present {
		out["stream"] = req.Params.Stream.Value
	}
	putOptRaw(out, "max_output_tokens", req.Params.MaxTokens)
	putOptRaw(out, "tools", req.Params.Tools)
	putOptRaw(out, "tool_choice", req.Params.ToolChoice)
	putOptRaw(out, "top_p", req.Params.TopP)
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
