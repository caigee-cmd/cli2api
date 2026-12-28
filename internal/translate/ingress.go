package translate

import (
	"bytes"
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/codec"
	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

// decodeWireJSON keeps valid bodies on the allocation-light json.Unmarshal path.
// Malformed bodies are rare, so decode them once more with json.Decoder to
// preserve the error text the gateway exposed before the request reader stopped
// validating every body. Trailing JSON values still surface from json.Unmarshal.
func decodeWireJSON(body []byte, dst any) error {
	if err := json.Unmarshal(body, dst); err != nil {
		var raw json.RawMessage
		if decoderErr := json.NewDecoder(bytes.NewReader(body)).Decode(&raw); decoderErr != nil {
			return decoderErr
		}
		return err
	}
	return nil
}

// ParseChat decodes an OpenAI chat body: wire unmarshal for fields IR does not
// model yet (enable_thinking, …), then presence-overlays IR ClientParams.
func ParseChat(body []byte) (ChatRequest, error) {
	var req ChatRequest
	if err := decodeWireJSON(body, &req); err != nil {
		return req, err
	}
	irReq, err := codec.DecodeChat(body)
	if err != nil {
		return req, err
	}
	// The wire unmarshal above already decoded "messages" into ChatRequest.Messages
	// from the same bytes, and the IR carries that array verbatim; skip the
	// duplicate decode of the largest field inside ApplyIRChatParams.
	irReq.Params.Messages = nil
	ApplyIRChatParams(&req, irReq)
	return req, nil
}

// ApplyIRChatParams overlays IR ClientParams onto dst using Opt presence so
// absent IR fields do not wipe values that live only on the wire unmarshal.
func ApplyIRChatParams(dst *ChatRequest, req ir.Request) {
	if dst == nil {
		return
	}
	if req.Params.Model != "" {
		dst.Model = req.Params.Model
	}
	if len(req.Params.Messages) > 0 {
		var msgs []ChatMessage
		if err := json.Unmarshal(req.Params.Messages, &msgs); err == nil {
			dst.Messages = msgs
		}
	}
	if req.Params.Stream.Present {
		dst.Stream = req.Params.Stream.Value
	}
	if req.Params.MaxTokens.Present {
		dst.MaxTokens = append(json.RawMessage(nil), req.Params.MaxTokens.Value...)
	}
	if req.Params.MaxCompletionTokens.Present {
		dst.MaxCompletionTokens = append(json.RawMessage(nil), req.Params.MaxCompletionTokens.Value...)
	}
	if req.Params.MaxInputTokens.Present {
		dst.MaxInputTokens = append(json.RawMessage(nil), req.Params.MaxInputTokens.Value...)
	}
	if req.Params.Temperature.Present {
		dst.Temperature = append(json.RawMessage(nil), req.Params.Temperature.Value...)
	}
	if req.Params.TopP.Present {
		dst.TopP = append(json.RawMessage(nil), req.Params.TopP.Value...)
	}
	if req.Params.TopK.Present {
		dst.TopK = append(json.RawMessage(nil), req.Params.TopK.Value...)
	}
	if req.Params.Stop.Present {
		dst.Stop = append(json.RawMessage(nil), req.Params.Stop.Value...)
	}
	if req.Params.Tools.Present {
		dst.Tools = append(json.RawMessage(nil), req.Params.Tools.Value...)
	}
	if req.Params.ToolChoice.Present {
		dst.ToolChoice = append(json.RawMessage(nil), req.Params.ToolChoice.Value...)
	}
	if req.Params.ReasoningEffort.Present {
		raw, err := json.Marshal(req.Params.ReasoningEffort.Value)
		if err == nil {
			dst.ReasoningEffort = raw
		}
	}
	if req.Params.ReasoningBudgetTokens.Present {
		dst.ReasoningBudgetTokens = append(json.RawMessage(nil), req.Params.ReasoningBudgetTokens.Value...)
	}
	if req.Params.ResponseFormat.Present {
		dst.ResponseFormat = append(json.RawMessage(nil), req.Params.ResponseFormat.Value...)
	}
	if req.Params.ParallelToolCalls.Present {
		v := req.Params.ParallelToolCalls.Value
		dst.ParallelToolCalls = &v
	}
}

// ChatRequestFromIR maps IR ClientParams onto a fresh ChatRequest.
func ChatRequestFromIR(req ir.Request) ChatRequest {
	var out ChatRequest
	ApplyIRChatParams(&out, req)
	return out
}

// ParseMessages decodes an Anthropic Messages body. The wire struct already
// models every ClientParams member the IR overlay would copy, so a second
// top-level decode cannot change the result.
func ParseMessages(body []byte) (AnthropicMessagesRequest, error) {
	envelope, err := ParseMessagesEnvelope(body)
	if err != nil {
		return AnthropicMessagesRequest{}, err
	}
	return envelope.Request, nil
}

// ApplyIRMessagesParams overlays IR ClientParams onto an Anthropic messages request.
func ApplyIRMessagesParams(dst *AnthropicMessagesRequest, req ir.Request) {
	if dst == nil {
		return
	}
	if req.Params.Model != "" {
		dst.Model = req.Params.Model
	}
	if len(req.Params.Messages) > 0 {
		var msgs []AnthropicMessage
		if err := json.Unmarshal(req.Params.Messages, &msgs); err == nil {
			dst.Messages = msgs
		}
	}
	if req.Params.Stream.Present {
		dst.Stream = req.Params.Stream.Value
	}
	if req.Params.MaxTokens.Present {
		dst.MaxTokens = append(json.RawMessage(nil), req.Params.MaxTokens.Value...)
	}
	if req.Params.Temperature.Present {
		dst.Temperature = append(json.RawMessage(nil), req.Params.Temperature.Value...)
	}
	if req.Params.TopP.Present {
		dst.TopP = append(json.RawMessage(nil), req.Params.TopP.Value...)
	}
	if req.Params.Tools.Present {
		dst.Tools = append(json.RawMessage(nil), req.Params.Tools.Value...)
	}
	if req.Params.ToolChoice.Present {
		dst.ToolChoice = append(json.RawMessage(nil), req.Params.ToolChoice.Value...)
	}
	if v, ok := req.Extras["system"]; ok {
		dst.System = append(json.RawMessage(nil), v...)
	}
	if v, ok := req.Extras["thinking"]; ok {
		dst.Thinking = append(json.RawMessage(nil), v...)
	}
	if v, ok := req.Extras["stop_sequences"]; ok {
		dst.StopSequences = append(json.RawMessage(nil), v...)
	}
}

// ParseResponses validates a Responses body, then overlays IR ClientParams via
// RebuildNativeResponses. Unknown top-level keys keep original RawMessage bytes.
func ParseResponses(body []byte) (*NativeResponsesRequest, error) {
	native, err := ParseNativeResponses(body)
	if err != nil {
		return nil, err
	}
	irReq := codec.DecodeResponsesFields(native.fields)
	overlay := irResponsesOverlay(irReq)
	changed := false
	for key, value := range overlay {
		if !bytes.Equal(bytes.TrimSpace(native.fields[key]), value) {
			changed = true
			break
		}
	}
	if !changed {
		// Overlaying the IR would reproduce every wire member byte for byte;
		// keep the original immutable request instead of copying and rebuilding.
		return native, nil
	}
	fields := native.Fields()
	for key, value := range overlay {
		fields[key] = value
	}
	return RebuildNativeResponses(fields)
}

// irResponsesOverlay returns the top-level members the IR overlay sets for req.
func irResponsesOverlay(req ir.Request) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, 8)
	if req.Params.Model != "" {
		if raw, err := json.Marshal(req.Params.Model); err == nil {
			out["model"] = raw
		}
	}
	if len(req.Params.Messages) > 0 {
		out["input"] = req.Params.Messages
	}
	if req.Params.Stream.Present {
		if raw, err := json.Marshal(req.Params.Stream.Value); err == nil {
			out["stream"] = raw
		}
	}
	if req.Params.MaxTokens.Present {
		out["max_output_tokens"] = req.Params.MaxTokens.Value
	}
	if req.Params.Tools.Present {
		out["tools"] = req.Params.Tools.Value
	}
	if req.Params.ToolChoice.Present {
		out["tool_choice"] = req.Params.ToolChoice.Value
	}
	if req.Params.TopP.Present {
		out["top_p"] = req.Params.TopP.Value
	}
	if req.Params.ParallelToolCalls.Present {
		if raw, err := json.Marshal(req.Params.ParallelToolCalls.Value); err == nil {
			out["parallel_tool_calls"] = raw
		}
	}
	return out
}
