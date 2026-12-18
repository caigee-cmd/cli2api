package codec

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

var messagesKnown = map[string]struct{}{
	"model": {}, "messages": {}, "stream": {}, "max_tokens": {},
	"temperature": {}, "top_p": {}, "tools": {}, "tool_choice": {},
	"system": {}, "thinking": {}, "stop_sequences": {},
}

// DecodeMessages ingress for Anthropic Messages API.
func DecodeMessages(body []byte) (ir.Request, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return ir.Request{}, err
	}
	req := ir.Request{
		Protocol: "messages",
		RawBody:  append(json.RawMessage(nil), body...),
		Extras:   ir.VendorExtras{},
	}
	if m, ok := raw["model"]; ok {
		_ = json.Unmarshal(m, &req.Params.Model)
	}
	if msg, ok := raw["messages"]; ok {
		req.Params.Messages = msg
	}
	decodeRawOpt(raw, "max_tokens", &req.Params.MaxTokens, &req.Params.Presence.MaxTokens)
	decodeBoolOpt(raw, "stream", &req.Params.Stream, &req.Params.Presence.Stream)
	decodeRawOpt(raw, "temperature", &req.Params.Temperature, &req.Params.Presence.Temperature)
	decodeRawOpt(raw, "top_p", &req.Params.TopP, &req.Params.Presence.TopP)
	decodeRawOpt(raw, "tools", &req.Params.Tools, nil)
	decodeRawOpt(raw, "tool_choice", &req.Params.ToolChoice, &req.Params.Presence.ToolChoice)
	for k, v := range raw {
		if _, ok := messagesKnown[k]; !ok {
			req.Extras[k] = v
		}
	}
	// system / thinking / stop_sequences stay in Extras so Identity/Raw keep them.
	for _, key := range []string{"system", "thinking", "stop_sequences"} {
		if v, ok := raw[key]; ok {
			req.Extras[key] = v
		}
	}
	return req, nil
}

// EncodeMessages Identity returns RawBody when present.
func EncodeMessages(req ir.Request, tier Tier) ([]byte, error) {
	if tier == TierIdentity && len(req.RawBody) > 0 {
		return req.RawBody, nil
	}
	out := map[string]any{}
	if req.Params.Model != "" {
		out["model"] = req.Params.Model
	}
	putRawJSON(out, "messages", req.Params.Messages)
	putOptRaw(out, "max_tokens", req.Params.MaxTokens)
	if req.Params.Stream.Present {
		out["stream"] = req.Params.Stream.Value
	}
	putOptRaw(out, "temperature", req.Params.Temperature)
	putOptRaw(out, "top_p", req.Params.TopP)
	putOptRaw(out, "tools", req.Params.Tools)
	putOptRaw(out, "tool_choice", req.Params.ToolChoice)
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
