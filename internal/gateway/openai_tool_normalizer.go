package gateway

import (
	"encoding/json"
	"strconv"

	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

// openAIToolNormalizer relays content and metadata frame by frame, but holds
// tool-call fragments until the canonical reducer seals the turn. A client that
// concatenates damaged upstream fragments would otherwise abort with "arguments
// are invalid JSON"; the reducer either repairs safe damage or fails the turn.
type openAIToolNormalizer struct {
	finish string
	meta   map[string]any

	canonical       *toolcall.Reducer
	canonicalResult toolcall.TurnResult
	canonicalErr    error
}

func newOpenAIToolNormalizer(request ...toolcall.Request) *openAIToolNormalizer {
	var declared toolcall.Request
	if len(request) > 0 {
		declared = request[0]
	}
	return &openAIToolNormalizer{canonical: toolcall.NewReducer(declared)}
}

// absorb consumes one chunk payload and returns the payload that should still
// be relayed, or nil when the chunk carried nothing but tool-call fragments.
func (n *openAIToolNormalizer) absorb(payload map[string]any) map[string]any {
	choices, ok := payload["choices"].([]any)
	if !ok || len(choices) == 0 {
		return payload
	}
	for _, key := range []string{"id", "object", "created", "model", "system_fingerprint"} {
		if value, ok := payload[key]; ok && value != nil {
			if n.meta == nil {
				n.meta = map[string]any{}
			}
			n.meta[key] = value
		}
	}
	dropped := false
	for _, rawChoice := range choices {
		choice, ok := rawChoice.(map[string]any)
		if !ok {
			continue
		}
		finish := ""
		if value, ok := choice["finish_reason"].(string); ok && value != "" {
			n.finish = value
			finish = value
			delete(choice, "finish_reason")
		}
		delta, ok := choice["delta"].(map[string]any)
		if !ok {
			continue
		}
		rawCalls, hasCalls := delta["tool_calls"].([]any)
		chatDelta := canonicalChatDelta(delta, rawCalls)
		chatDelta.FinishReason = finish
		if _, err := n.canonical.Absorb(chatDelta); err != nil {
			n.canonicalErr = err
		}
		if !hasCalls || len(rawCalls) == 0 {
			continue
		}
		delete(delta, "tool_calls")
		if len(delta) == 0 && choice["finish_reason"] == nil {
			dropped = true
		}
	}
	if dropped {
		return nil
	}
	return payload
}

func canonicalChatDelta(delta map[string]any, rawCalls []any) toolcall.ChatDelta {
	chat := toolcall.ChatDelta{}
	if text, ok := delta["content"].(string); ok {
		chat.Content = text
	}
	if reasoning, ok := delta["reasoning_content"].(string); ok {
		chat.Reasoning = reasoning
	}
	for position, rawCall := range rawCalls {
		call, ok := rawCall.(map[string]any)
		if !ok {
			continue
		}
		index := position
		if value, ok := call["index"].(float64); ok {
			index = int(value)
		}
		id, _ := call["id"].(string)
		function, _ := call["function"].(map[string]any)
		name, _ := function["name"].(string)
		chat.ToolCalls = append(chat.ToolCalls, toolcall.ChatToolDelta{
			Index:     &index,
			ID:        id,
			Name:      name,
			Arguments: argumentFragment(rawArguments(function["arguments"])),
		})
	}
	return chat
}

// flushFrames returns one frame per canonical call, each carrying the full
// validated argument string, followed by the terminal finish frame.
func (n *openAIToolNormalizer) flushFrames() []map[string]any {
	result, err := n.canonical.Finish("done")
	n.canonicalResult = result
	if err != nil {
		n.canonicalErr = err
		return nil
	}
	frames := make([]map[string]any, 0, len(result.Calls)+1)
	for position := range result.Calls {
		call := result.Calls[position]
		id := call.InternalID
		if id == "" {
			id = "call_" + call.Name + "_" + strconv.Itoa(position)
		}
		frames = append(frames, n.frame(map[string]any{
			"index": position,
			"id":    id,
			"type":  "function",
			"function": map[string]any{
				"name":      call.Name,
				"arguments": string(call.Arguments),
			},
		}))
	}
	frames = append(frames, n.terminalFrame(result))
	return frames
}

func (n *openAIToolNormalizer) frame(call map[string]any) map[string]any {
	payload := map[string]any{
		"object": "chat.completion.chunk",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{"tool_calls": []any{call}},
			"finish_reason": nil,
		}},
	}
	for key, value := range n.meta {
		payload[key] = value
	}
	return payload
}

func (n *openAIToolNormalizer) canonicalFinishReason() string {
	if n.canonicalResult.Status == toolcall.TurnToolCalls {
		return "tool_calls"
	}
	if n.canonicalResult.FinishReason != "" {
		return n.canonicalResult.FinishReason
	}
	if n.finish != "" {
		return n.finish
	}
	return "stop"
}

func (n *openAIToolNormalizer) terminalFrame(result toolcall.TurnResult) map[string]any {
	finish := result.FinishReason
	if result.Status == toolcall.TurnToolCalls {
		finish = "tool_calls"
	} else if finish == "" {
		finish = "stop"
	}
	payload := map[string]any{
		"object": "chat.completion.chunk",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": finish,
		}},
	}
	for key, value := range n.meta {
		payload[key] = value
	}
	return payload
}

func rawArguments(value any) json.RawMessage {
	if value == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return encoded
}
