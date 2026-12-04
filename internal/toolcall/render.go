package toolcall

import (
	"encoding/json"
	"fmt"
)

// ChatOutput is the buffered Chat Completions representation of one turn.
type ChatOutput struct {
	Text         string
	Reasoning    string
	FinishReason string
	Calls        []Call
}

// ContentBlock is one Anthropic Messages content block.
type ContentBlock struct {
	Type  string
	Text  string
	ID    string
	Name  string
	Input json.RawMessage
}

// ResponseItem is one Responses API output item.
type ResponseItem struct {
	Type      string
	ID        string
	CallID    string
	Name      string
	Arguments string
	Status    string
	Content   []ContentBlock
}

// RenderChatStream replays buffered Chat chunks through the canonical reducer
// and emits deterministic Chat chunks. It is used by tests and by adapters that
// need to re-normalize a buffered stream.
func RenderChatStream(request Request, deltas []ChatDelta) ([]ChatDelta, TurnResult, error) {
	reducer := NewReducer(request)
	for index := range deltas {
		if _, err := reducer.Absorb(deltas[index]); err != nil {
			return nil, reducer.snapshotResult(), err
		}
	}
	result, err := reducer.Finish("done")
	if err != nil {
		return nil, result, err
	}
	out := make([]ChatDelta, 0, len(result.Calls)+2)
	if result.Text != "" || result.Reasoning != "" {
		out = append(out, ChatDelta{Content: result.Text, Reasoning: result.Reasoning})
	}
	for index := range result.Calls {
		if result.Status == TurnTruncated {
			break
		}
		call := result.Calls[index]
		callIndex := index
		out = append(out, ChatDelta{ToolCalls: []ChatToolDelta{{
			Index:     &callIndex,
			ID:        call.InternalID,
			Type:      "function",
			Name:      call.Name,
			Arguments: string(call.Arguments),
		}}})
	}
	finish := result.FinishReason
	if result.Status == TurnToolCalls {
		finish = "tool_calls"
	} else if finish == "" {
		finish = "stop"
	}
	out = append(out, ChatDelta{FinishReason: finish})
	return out, result, nil
}

// ReduceChatCompletion folds one buffered assistant turn into the canonical
// result. Callers must use this instead of trusting adapter JSON directly:
// argument and choice violations become errors, never a synthesized success.
func ReduceChatCompletion(request Request, content, reasoning, finishReason string, rawCalls json.RawMessage) (TurnResult, error) {
	reducer := NewReducer(request)
	delta := ChatDelta{Content: content, Reasoning: reasoning, FinishReason: finishReason}
	if len(rawCalls) > 0 && string(rawCalls) != "null" {
		var calls []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		}
		if err := json.Unmarshal(rawCalls, &calls); err != nil {
			return TurnResult{}, fmt.Errorf("tool_calls: %w", err)
		}
		for index, call := range calls {
			callIndex := index
			delta.ToolCalls = append(delta.ToolCalls, ChatToolDelta{
				Index:     &callIndex,
				ID:        call.ID,
				Type:      call.Type,
				Name:      call.Function.Name,
				Arguments: call.Function.Arguments,
			})
		}
	}
	if _, err := reducer.Absorb(delta); err != nil {
		return reducer.snapshotResult(), err
	}
	return reducer.Finish("done")
}

func RenderChat(result TurnResult) ChatOutput {
	switch result.Status {
	case TurnFailed, TurnInvalid, TurnCanceled:
		return ChatOutput{FinishReason: "error"}
	case TurnTruncated:
		return ChatOutput{Text: result.Text, Reasoning: result.Reasoning, FinishReason: finishReasonFor(result)}
	}
	return ChatOutput{
		Text:         result.Text,
		Reasoning:    result.Reasoning,
		FinishReason: finishReasonFor(result),
		Calls:        append([]Call(nil), result.Calls...),
	}
}

func finishReasonFor(result TurnResult) string {
	if result.Status == TurnToolCalls {
		return "tool_calls"
	}
	if result.FinishReason != "" {
		return result.FinishReason
	}
	return "stop"
}

// RenderMessagesBlocks renders only valid turns. A failed or truncated turn is
// never converted into a successful content block list.
func RenderMessagesBlocks(result TurnResult) ([]ContentBlock, error) {
	if result.Status == TurnFailed || result.Status == TurnTruncated || result.Status == TurnInvalid || result.Status == TurnCanceled {
		return nil, failureFor(result)
	}
	blocks := make([]ContentBlock, 0, len(result.Calls)+1)
	if result.Text != "" {
		blocks = append(blocks, ContentBlock{Type: "text", Text: result.Text})
	}
	for _, call := range result.Calls {
		if err := requireCompletedCall(call); err != nil {
			return nil, err
		}
		input := call.Arguments
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		blocks = append(blocks, ContentBlock{
			Type:  "tool_use",
			ID:    call.InternalID,
			Name:  call.Name,
			Input: input,
		})
	}
	return blocks, nil
}

// RenderResponsesItems renders only valid turns. Function call items are never
// emitted when the reducer marked their arguments invalid.
func RenderResponsesItems(result TurnResult) ([]ResponseItem, error) {
	if result.Status == TurnFailed || result.Status == TurnTruncated || result.Status == TurnInvalid || result.Status == TurnCanceled {
		return nil, failureFor(result)
	}
	items := make([]ResponseItem, 0, len(result.Calls)+1)
	if result.Text != "" {
		items = append(items, ResponseItem{
			Type:    "message",
			ID:      "msg_" + stablePart(result.Protocol),
			Status:  "completed",
			Content: []ContentBlock{{Type: "output_text", Text: result.Text}},
		})
	}
	for _, call := range result.Calls {
		if err := requireCompletedCall(call); err != nil {
			return nil, err
		}
		items = append(items, ResponseItem{
			Type:      "function_call",
			ID:        "fc_" + call.InternalID,
			CallID:    call.InternalID,
			Name:      call.Name,
			Arguments: string(call.Arguments),
			Status:    "completed",
		})
	}
	return items, nil
}

func requireCompletedCall(call Call) error {
	if call.Status != CallCompleted {
		if call.Error != "" {
			return fmt.Errorf("%s", call.Error)
		}
		return fmt.Errorf("tool call %q is %s", call.InternalID, call.Status)
	}
	return nil
}

func failureFor(result TurnResult) error {
	if result.Error != "" {
		return fmt.Errorf("%s", result.Error)
	}
	return fmt.Errorf("turn %s cannot be rendered as success", result.Status)
}

func stablePart(protocol Protocol) string {
	if protocol == "" {
		return "chat"
	}
	return string(protocol)
}

func (r *Reducer) snapshotResult() TurnResult {
	result := TurnResult{
		Protocol:         r.request.Protocol,
		Text:             r.text.String(),
		Reasoning:        r.reasoning.String(),
		FinishReason:     r.finishReason,
		UpstreamTerminal: r.terminal,
		Status:           TurnFailed,
	}
	if r.err != nil {
		result.Error = r.err.Error()
	}
	for _, id := range r.order {
		if call := r.calls[id]; call != nil {
			result.Calls = append(result.Calls, *call)
		}
	}
	return result
}
