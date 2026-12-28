package translate

import (
	"encoding/json"
	"strings"
)

// ResponsesEvent is the accounting view of one OpenAI Responses SSE event.
// The stream relay and the non-stream collector both read events through it,
// so "what counts as terminal" and "where usage lives" are decided once.
type ResponsesEvent struct {
	Type string
	// Terminal marks response.completed / response.incomplete /
	// response.failed and bare error events.
	Terminal bool
	// FinishReason is empty on response.completed (prefer omit over inventing
	// "stop"), "length" on incomplete, or "error" on failed/error events.
	//
	// incomplete→"length" is an intentional Responses↔Chat Completions
	// semantic map (not invent-on-omit): truncated Responses streams emit
	// response.incomplete; Chat clients expect finish_reason "length". The
	// gateway maps "length" back to response.incomplete + max_output_tokens.
	FinishReason string
	// Response is the full response object carried by a terminal success
	// event, verbatim.
	Response json.RawMessage
	// Usage is present only when the terminal event reported it.
	InputTokens      *int
	OutputTokens     *int
	CachedTokens     *int
	CacheWriteTokens *int
	ReasoningTokens  *int
	// FirstToken marks an output delta (first-token timing).
	FirstToken bool
}

func isOutputTextDelta(eventType string) bool {
	return strings.HasSuffix(eventType, "output_text.delta")
}

// ParseResponsesEvent decodes one SSE data payload. ok is false for payloads
// that are not a JSON object with a type (keep-alives, [DONE], junk).
func ParseResponsesEvent(data string) (ResponsesEvent, bool) {
	payload := strings.TrimSpace(data)
	if payload == "" || payload == "[DONE]" {
		return ResponsesEvent{}, false
	}
	var envelope struct {
		Type     string          `json:"type"`
		Response json.RawMessage `json:"response"`
	}
	if json.Unmarshal([]byte(payload), &envelope) != nil || envelope.Type == "" {
		return ResponsesEvent{}, false
	}
	event := ResponsesEvent{Type: envelope.Type, FirstToken: isOutputTextDelta(envelope.Type)}
	switch envelope.Type {
	case "response.completed":
		// Pass-through: completed is terminal but carries no OpenAI finish_reason.
		// Prefer omit over inventing "stop"; callers use Terminal / status.
		event.Terminal = true
	case "response.incomplete":
		// Intentional semantic map: Responses incomplete ↔ Chat "length".
		event.Terminal, event.FinishReason = true, "length"
	case "response.failed", "error":
		event.Terminal, event.FinishReason = true, "error"
		return event, true
	default:
		return event, true
	}
	event.Response = append(json.RawMessage(nil), envelope.Response...)
	var body struct {
		Usage *struct {
			InputTokens        *int `json:"input_tokens"`
			OutputTokens       *int `json:"output_tokens"`
			InputTokensDetails *struct {
				CachedTokens     *int `json:"cached_tokens"`
				CacheWriteTokens *int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
			OutputTokensDetails *struct {
				ReasoningTokens *int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if json.Unmarshal(envelope.Response, &body) == nil && body.Usage != nil {
		event.InputTokens = body.Usage.InputTokens
		event.OutputTokens = body.Usage.OutputTokens
		if body.Usage.InputTokensDetails != nil {
			event.CachedTokens = body.Usage.InputTokensDetails.CachedTokens
			event.CacheWriteTokens = body.Usage.InputTokensDetails.CacheWriteTokens
		}
		if body.Usage.OutputTokensDetails != nil {
			event.ReasoningTokens = body.Usage.OutputTokensDetails.ReasoningTokens
		}
	}
	return event, true
}

// HasOutput reports whether the event carries generated content or a tool
// call. Relays only need to inspect the payload until the first such event.
func (event ResponsesEvent) HasOutput(data string) bool {
	switch event.Type {
	case "response.completed", "response.incomplete":
		var response struct {
			Output []responsesOutputItem
		}
		if json.Unmarshal(event.Response, &response) == nil {
			for _, item := range response.Output {
				if item.hasOutput() {
					return true
				}
			}
		}
		return false
	case "response.output_item.added", "response.output_item.done",
		"response.output_text.delta", "response.refusal.delta",
		"response.reasoning_text.delta", "response.reasoning_summary_text.delta",
		"response.function_call_arguments.delta", "response.custom_tool_call_input.delta",
		"response.mcp_call_arguments.delta", "response.code_interpreter_call_code.delta",
		"response.output_text.done", "response.refusal.done",
		"response.reasoning_text.done", "response.reasoning_summary_text.done",
		"response.function_call_arguments.done", "response.custom_tool_call_input.done":
		var frame struct {
			Delta, Text, Refusal, Name, Arguments, Input string
			Item                                         responsesOutputItem
		}
		return json.Unmarshal([]byte(data), &frame) == nil &&
			(frame.Delta != "" || frame.Text != "" || frame.Refusal != "" || frame.Name != "" ||
				frame.Arguments != "" || frame.Input != "" || frame.Item.hasOutput())
	default:
		return false
	}
}

type responsesOutputItem struct {
	Type, ID, Name   string
	EncryptedContent string `json:"encrypted_content"`
	Content          []struct{ Text, Refusal string }
	Summary          []struct{ Text string }
}

func (item responsesOutputItem) hasOutput() bool {
	switch item.Type {
	case "message":
		for _, part := range item.Content {
			if part.Text != "" || part.Refusal != "" {
				return true
			}
		}
	case "reasoning":
		if item.EncryptedContent != "" {
			return true
		}
		for _, part := range item.Summary {
			if part.Text != "" {
				return true
			}
		}
	case "function_call", "custom_tool_call", "mcp_call":
		return item.Name != ""
	case "web_search_call", "file_search_call", "code_interpreter_call", "computer_call", "image_generation_call":
		return item.ID != ""
	}
	return false
}
