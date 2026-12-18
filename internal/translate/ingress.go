package translate

import (
	"encoding/json"

	"github.com/caigee-cmd/cli2api/internal/core/codec"
	"github.com/caigee-cmd/cli2api/internal/core/ir"
)

// ParseChat decodes an OpenAI chat body: wire unmarshal for fields IR does not
// model yet (enable_thinking, …), then presence-overlays IR ClientParams.
func ParseChat(body []byte) (ChatRequest, error) {
	var req ChatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return req, err
	}
	irReq, err := codec.DecodeChat(body)
	if err != nil {
		return req, err
	}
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

// ParseMessages decodes an Anthropic Messages body with IR ClientParams overlay.
func ParseMessages(body []byte) (AnthropicMessagesRequest, error) {
	var req AnthropicMessagesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return req, err
	}
	irReq, err := codec.DecodeMessages(body)
	if err != nil {
		return req, err
	}
	ApplyIRMessagesParams(&req, irReq)
	return req, nil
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
	irReq, err := codec.DecodeResponses(body)
	if err != nil {
		return nil, err
	}
	fields := native.Fields()
	ApplyIRResponsesFields(fields, irReq)
	return RebuildNativeResponses(fields)
}

// ApplyIRResponsesFields overlays IR ClientParams onto a Responses fields map.
func ApplyIRResponsesFields(dst map[string]json.RawMessage, req ir.Request) {
	if dst == nil {
		return
	}
	if req.Params.Model != "" {
		if raw, err := json.Marshal(req.Params.Model); err == nil {
			dst["model"] = raw
		}
	}
	if len(req.Params.Messages) > 0 {
		dst["input"] = append(json.RawMessage(nil), req.Params.Messages...)
	}
	if req.Params.Stream.Present {
		if raw, err := json.Marshal(req.Params.Stream.Value); err == nil {
			dst["stream"] = raw
		}
	}
	if req.Params.MaxTokens.Present {
		dst["max_output_tokens"] = append(json.RawMessage(nil), req.Params.MaxTokens.Value...)
	}
	if req.Params.Tools.Present {
		dst["tools"] = append(json.RawMessage(nil), req.Params.Tools.Value...)
	}
	if req.Params.ToolChoice.Present {
		dst["tool_choice"] = append(json.RawMessage(nil), req.Params.ToolChoice.Value...)
	}
	if req.Params.TopP.Present {
		dst["top_p"] = append(json.RawMessage(nil), req.Params.TopP.Value...)
	}
	if req.Params.ParallelToolCalls.Present {
		if raw, err := json.Marshal(req.Params.ParallelToolCalls.Value); err == nil {
			dst["parallel_tool_calls"] = raw
		}
	}
}
