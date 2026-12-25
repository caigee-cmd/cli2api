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
	req := DecodeResponsesFields(raw)
	req.RawBody = append(json.RawMessage(nil), body...)
	return req, nil
}

// DecodeResponsesFields builds the Responses IR from top-level members that the
// caller already decoded. It does not set RawBody: this entry point exists for
// ingress paths that retain validated members and must not decode the whole
// request a second time.
func DecodeResponsesFields(raw map[string]json.RawMessage) ir.Request {
	req := ir.Request{
		Protocol: "responses",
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
	return req
}
