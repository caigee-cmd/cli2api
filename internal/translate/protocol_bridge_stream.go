package translate

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

type protocolBridgeBlock struct {
	kind        string
	blockIndex  int
	outputIndex int
	itemID      string
	callID      string
	name        string
	text        strings.Builder
	args        strings.Builder
	signature   strings.Builder
	closed      bool
}

func writeProtocolEvent(dst io.Writer, eventType string, payload map[string]any) error {
	if dst == nil {
		return io.ErrClosedPipe
	}
	if payload == nil {
		payload = map[string]any{}
	}
	if _, ok := payload["type"]; !ok {
		payload["type"] = eventType
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(dst, "event: %s\ndata: %s\n\n", eventType, encoded); err != nil {
		return err
	}
	return nil
}

func anyInt(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	default:
		return 0
	}
}

// AnthropicSSEToResponsesSSE converts Anthropic Messages SSE directly into
// OpenAI Responses SSE events. It never synthesizes an intermediate Chat
// completion stream. Unknown content-bearing events fail closed with a
// field-level capability error.
func AnthropicSSEToResponsesSSE(dst io.Writer, src io.Reader, model, requestID string) error {
	responseID := "resp_" + strings.TrimSpace(requestID)
	if strings.TrimSpace(requestID) == "" {
		responseID = "resp_bridge"
	}
	responseModel := strings.TrimSpace(model)
	started := false
	terminal := false
	nextOutput := 0
	blocksByIndex := map[int]*protocolBridgeBlock{}
	order := make([]*protocolBridgeBlock, 0)
	usage := map[string]any{}
	stopReason := ""

	emit := func(eventType string, payload map[string]any) error {
		return writeProtocolEvent(dst, eventType, payload)
	}
	ensureStarted := func() error {
		if started {
			return nil
		}
		started = true
		return emit("response.created", map[string]any{
			"response": map[string]any{
				"id": responseID, "object": "response", "created_at": time.Now().Unix(),
				"status": "in_progress", "model": responseModel, "output": []any{},
			},
		})
	}
	closeBlock := func(block *protocolBridgeBlock) error {
		if block == nil || block.closed {
			return nil
		}
		block.closed = true
		switch block.kind {
		case "text":
			text := block.text.String()
			if err := emit("response.output_text.done", map[string]any{
				"item_id": block.itemID, "output_index": block.outputIndex, "content_index": 0, "text": text,
			}); err != nil {
				return err
			}
			if err := emit("response.content_part.done", map[string]any{
				"item_id": block.itemID, "output_index": block.outputIndex, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}},
			}); err != nil {
				return err
			}
			return emit("response.output_item.done", map[string]any{
				"output_index": block.outputIndex,
				"item": map[string]any{
					"id": block.itemID, "type": "message", "status": "completed", "role": "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}},
				},
			})
		case "tool_use":
			args := block.args.String()
			if err := emit("response.function_call_arguments.done", map[string]any{
				"item_id": block.itemID, "output_index": block.outputIndex, "arguments": args,
			}); err != nil {
				return err
			}
			return emit("response.output_item.done", map[string]any{
				"output_index": block.outputIndex,
				"item": map[string]any{
					"id": block.itemID, "type": "function_call", "status": "completed",
					"call_id": block.callID, "name": block.name, "arguments": args,
				},
			})
		case "thinking", "redacted_thinking":
			text := block.text.String()
			if err := emit("response.reasoning_summary_text.done", map[string]any{
				"item_id": block.itemID, "output_index": block.outputIndex, "summary_index": 0, "text": text,
			}); err != nil {
				return err
			}
			if err := emit("response.reasoning_summary_part.done", map[string]any{
				"item_id": block.itemID, "output_index": block.outputIndex, "summary_index": 0,
				"part": map[string]any{"type": "summary_text", "text": text},
			}); err != nil {
				return err
			}
			item := map[string]any{
				"id": block.itemID, "type": "reasoning", "status": "completed",
				"summary": []any{map[string]any{"type": "summary_text", "text": text}},
			}
			if sig := block.signature.String(); sig != "" {
				item["encrypted_content"] = sig
			}
			return emit("response.output_item.done", map[string]any{"output_index": block.outputIndex, "item": item})
		}
		return nil
	}
	startBlock := func(index int, block map[string]json.RawMessage) (*protocolBridgeBlock, error) {
		if err := ensureStarted(); err != nil {
			return nil, err
		}
		kind := rawMapString(block, "type")
		state := &protocolBridgeBlock{kind: kind, blockIndex: index, outputIndex: nextOutput}
		nextOutput++
		switch kind {
		case "text":
			state.itemID = fmt.Sprintf("msg_%s_%d", responseID, index)
			state.text.WriteString(rawMapContentString(block, "text"))
			if err := emit("response.output_item.added", map[string]any{
				"output_index": state.outputIndex,
				"item":         map[string]any{"id": state.itemID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}},
			}); err != nil {
				return nil, err
			}
			if err := emit("response.content_part.added", map[string]any{
				"item_id": state.itemID, "output_index": state.outputIndex, "content_index": 0,
				"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}},
			}); err != nil {
				return nil, err
			}
		case "tool_use":
			state.callID = rawMapString(block, "id")
			state.name = rawMapString(block, "name")
			if state.callID == "" || state.name == "" {
				return nil, protocolFieldError(fmt.Sprintf("content_block[%d]", index), "responses", "tool_use requires id and name")
			}
			state.itemID = "fc_" + state.callID
			if err := emit("response.output_item.added", map[string]any{
				"output_index": state.outputIndex,
				"item": map[string]any{
					"id": state.itemID, "type": "function_call", "status": "in_progress",
					"call_id": state.callID, "name": state.name, "arguments": "",
				},
			}); err != nil {
				return nil, err
			}
		case "thinking", "redacted_thinking":
			state.itemID = fmt.Sprintf("rs_%s_%d", responseID, index)
			if kind == "thinking" {
				state.text.WriteString(rawMapContentString(block, "thinking"))
				state.signature.WriteString(rawMapString(block, "signature"))
			} else {
				state.signature.WriteString(rawMapString(block, "data"))
			}
			if err := emit("response.output_item.added", map[string]any{
				"output_index": state.outputIndex,
				"item":         map[string]any{"id": state.itemID, "type": "reasoning", "status": "in_progress", "summary": []any{}},
			}); err != nil {
				return nil, err
			}
			if err := emit("response.reasoning_summary_part.added", map[string]any{
				"item_id": state.itemID, "output_index": state.outputIndex, "summary_index": 0,
				"part": map[string]any{"type": "summary_text", "text": ""},
			}); err != nil {
				return nil, err
			}
		default:
			return nil, protocolFieldError(fmt.Sprintf("content_block[%d].type", index), "responses", "unsupported Anthropic content block %q", kind)
		}
		blocksByIndex[index] = state
		order = append(order, state)
		return state, nil
	}
	err := readSSEFrames(src, func(eventName, data string) error {
		if strings.TrimSpace(data) == "" || strings.TrimSpace(data) == "[DONE]" {
			return nil
		}
		var event map[string]json.RawMessage
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return err
		}
		eventType := rawMapString(event, "type")
		if eventType == "" {
			eventType = eventName
		}
		switch eventType {
		case "message_start":
			var message map[string]json.RawMessage
			if err := json.Unmarshal(event["message"], &message); err != nil {
				return protocolFieldError("message_start.message", "responses", "must be an object")
			}
			if id := rawMapString(message, "id"); id != "" {
				responseID = "resp_" + strings.TrimPrefix(id, "msg_")
			}
			if m := rawMapString(message, "model"); m != "" {
				responseModel = m
			}
			if raw, ok := message["usage"]; ok {
				_ = json.Unmarshal(raw, &usage)
			}
			return ensureStarted()
		case "content_block_start":
			index := rawInt(event["index"])
			var block map[string]json.RawMessage
			if err := json.Unmarshal(event["content_block"], &block); err != nil {
				return protocolFieldError(fmt.Sprintf("content_block[%d]", index), "responses", "must be an object")
			}
			_, err := startBlock(index, block)
			return err
		case "content_block_delta":
			index := rawInt(event["index"])
			block := blocksByIndex[index]
			if block == nil {
				return protocolFieldError(fmt.Sprintf("content_block[%d]", index), "responses", "delta for unknown content block")
			}
			var delta map[string]json.RawMessage
			if err := json.Unmarshal(event["delta"], &delta); err != nil {
				return protocolFieldError(fmt.Sprintf("content_block[%d].delta", index), "responses", "must be an object")
			}
			switch rawMapString(delta, "type") {
			case "text_delta":
				text := rawMapContentString(delta, "text")
				block.text.WriteString(text)
				return emit("response.output_text.delta", map[string]any{
					"item_id": block.itemID, "output_index": block.outputIndex, "content_index": 0, "delta": text,
				})
			case "input_json_delta":
				partial := rawMapContentString(delta, "partial_json")
				block.args.WriteString(partial)
				return emit("response.function_call_arguments.delta", map[string]any{
					"item_id": block.itemID, "output_index": block.outputIndex, "delta": partial,
				})
			case "thinking_delta":
				text := rawMapContentString(delta, "thinking")
				block.text.WriteString(text)
				return emit("response.reasoning_summary_text.delta", map[string]any{
					"item_id": block.itemID, "output_index": block.outputIndex, "summary_index": 0, "delta": text,
				})
			case "signature_delta":
				block.signature.WriteString(rawMapContentString(delta, "signature"))
				return nil
			default:
				return protocolFieldError(fmt.Sprintf("content_block[%d].delta.type", index), "responses", "unsupported delta type %q", rawMapString(delta, "type"))
			}
		case "content_block_stop":
			return closeBlock(blocksByIndex[rawInt(event["index"])])
		case "message_delta":
			var delta map[string]json.RawMessage
			if raw, ok := event["delta"]; ok && json.Unmarshal(raw, &delta) == nil {
				stopReason = rawMapString(delta, "stop_reason")
			}
			if raw, ok := event["usage"]; ok {
				var deltaUsage map[string]any
				if json.Unmarshal(raw, &deltaUsage) == nil {
					for key, value := range deltaUsage {
						usage[key] = value
					}
				}
			}
			return nil
		case "message_stop":
			for _, block := range order {
				if err := closeBlock(block); err != nil {
					return err
				}
			}
			if err := ensureStarted(); err != nil {
				return err
			}
			output := make([]any, 0, len(order))
			for _, block := range order {
				switch block.kind {
				case "text":
					output = append(output, map[string]any{
						"id": block.itemID, "type": "message", "status": "completed", "role": "assistant",
						"content": []any{map[string]any{"type": "output_text", "text": block.text.String(), "annotations": []any{}}},
					})
				case "tool_use":
					output = append(output, map[string]any{
						"id": block.itemID, "type": "function_call", "status": "completed",
						"call_id": block.callID, "name": block.name, "arguments": block.args.String(),
					})
				case "thinking", "redacted_thinking":
					item := map[string]any{
						"id": block.itemID, "type": "reasoning", "status": "completed",
						"summary": []any{map[string]any{"type": "summary_text", "text": block.text.String()}},
					}
					if sig := block.signature.String(); sig != "" {
						item["encrypted_content"] = sig
					}
					output = append(output, item)
				}
			}
			status := "completed"
			eventOut := "response.completed"
			if stopReason == "max_tokens" {
				status = "incomplete"
				eventOut = "response.incomplete"
			}
			usageMap := responsesUsageFromAnthropicMap(usage)
			response := map[string]any{
				"id": responseID, "object": "response", "created_at": time.Now().Unix(),
				"status": status, "model": responseModel, "output": output, "usage": usageMap,
			}
			if status == "incomplete" {
				response["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
			}
			terminal = true
			return emit(eventOut, map[string]any{"response": response})
		case "ping":
			return nil
		case "error":
			message := string(event["error"])
			_ = emit("error", map[string]any{"error": map[string]any{"type": "upstream_error", "message": message}})
			return fmt.Errorf("anthropic stream error: %s", message)
		default:
			return protocolFieldError("event", "responses", "unsupported Anthropic stream event %q", eventType)
		}
	})
	if err != nil {
		return err
	}
	if !terminal {
		return protocolFieldError("stream", "responses", "Anthropic stream ended before message_stop")
	}
	return nil
}

func responsesUsageFromAnthropicMap(usage map[string]any) map[string]any {
	input := anyInt(usage["input_tokens"])
	output := anyInt(usage["output_tokens"])
	cacheRead := anyInt(usage["cache_read_input_tokens"])
	cacheWrite := anyInt(usage["cache_creation_input_tokens"])
	out := map[string]any{"input_tokens": input, "output_tokens": output, "total_tokens": input + output}
	details := map[string]any{}
	if cacheRead > 0 {
		details["cached_tokens"] = cacheRead
	}
	if cacheWrite > 0 {
		details["cache_write_tokens"] = cacheWrite
	}
	if len(details) > 0 {
		out["input_tokens_details"] = details
	}
	return out
}

// ResponsesSSEToAnthropicSSE converts OpenAI Responses SSE directly into
// Anthropic Messages SSE. It never routes through OpenAI chat deltas, so
// function-call identity and reasoning summaries stay attached to the same
// output item.
func ResponsesSSEToAnthropicSSE(dst io.Writer, src io.Reader, model, requestID string) error {
	messageID := "msg_" + strings.TrimSpace(requestID)
	if strings.TrimSpace(requestID) == "" {
		messageID = "msg_bridge"
	}
	responseModel := strings.TrimSpace(model)
	started := false
	terminal := false
	hasRefusal := false
	nextBlock := 0
	blocksByOutput := map[int]*protocolBridgeBlock{}
	order := make([]*protocolBridgeBlock, 0)

	emit := func(eventType string, payload map[string]any) error {
		return writeProtocolEvent(dst, eventType, payload)
	}
	ensureStarted := func() error {
		if started {
			return nil
		}
		started = true
		return emit("message_start", map[string]any{
			"message": map[string]any{
				"id": messageID, "type": "message", "role": "assistant", "model": responseModel,
				"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
				"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
			},
		})
	}
	startBlock := func(outputIndex int, item map[string]json.RawMessage) (*protocolBridgeBlock, error) {
		if err := ensureStarted(); err != nil {
			return nil, err
		}
		kind := rawMapString(item, "type")
		state := &protocolBridgeBlock{kind: kind, outputIndex: outputIndex, blockIndex: nextBlock}
		nextBlock++
		switch kind {
		case "message":
			state.itemID = rawMapString(item, "id")
			if state.itemID == "" {
				state.itemID = fmt.Sprintf("msg_%s_%d", messageID, outputIndex)
			}
			if err := emit("content_block_start", map[string]any{
				"index": state.blockIndex, "content_block": map[string]any{"type": "text", "text": ""},
			}); err != nil {
				return nil, err
			}
		case "function_call":
			state.callID = rawMapString(item, "call_id")
			if state.callID == "" {
				state.callID = rawMapString(item, "id")
			}
			state.name = rawMapString(item, "name")
			if state.callID == "" || state.name == "" {
				return nil, protocolFieldError(fmt.Sprintf("output[%d]", outputIndex), "anthropic_messages", "function_call requires call_id and name")
			}
			state.itemID = rawMapString(item, "id")
			if state.itemID == "" {
				state.itemID = "fc_" + state.callID
			}
			if err := emit("content_block_start", map[string]any{
				"index": state.blockIndex,
				"content_block": map[string]any{
					"type": "tool_use", "id": state.callID, "name": state.name, "input": map[string]any{},
				},
			}); err != nil {
				return nil, err
			}
		case "reasoning":
			state.itemID = rawMapString(item, "id")
			if state.itemID == "" {
				state.itemID = fmt.Sprintf("rs_%s_%d", messageID, outputIndex)
			}
			state.signature = strings.Builder{}
			if sig := rawMapString(item, "encrypted_content"); sig != "" {
				state.signature.WriteString(sig)
			}
			if err := emit("content_block_start", map[string]any{
				"index": state.blockIndex, "content_block": map[string]any{"type": "thinking", "thinking": ""},
			}); err != nil {
				return nil, err
			}
		default:
			return nil, protocolFieldError(fmt.Sprintf("output[%d].type", outputIndex), "anthropic_messages", "unsupported Responses output item %q", kind)
		}
		blocksByOutput[outputIndex] = state
		order = append(order, state)
		return state, nil
	}
	closeBlock := func(block *protocolBridgeBlock) error {
		if block == nil || block.closed {
			return nil
		}
		if block.kind == "thinking" || block.kind == "reasoning" {
			if sig := block.signature.String(); sig != "" {
				if err := emit("content_block_delta", map[string]any{
					"index": block.blockIndex,
					"delta": map[string]any{"type": "signature_delta", "signature": sig},
				}); err != nil {
					return err
				}
			}
		}
		block.closed = true
		return emit("content_block_stop", map[string]any{"index": block.blockIndex})
	}
	blockForDelta := func(outputIndex int) (*protocolBridgeBlock, error) {
		if block := blocksByOutput[outputIndex]; block != nil {
			return block, nil
		}
		return startBlock(outputIndex, map[string]json.RawMessage{
			"type": json.RawMessage(`"message"`), "id": json.RawMessage(fmt.Sprintf(`"msg_%s_%d"`, messageID, outputIndex)),
		})
	}
	err := readSSEFrames(src, func(eventName, data string) error {
		if strings.TrimSpace(data) == "" || strings.TrimSpace(data) == "[DONE]" {
			return nil
		}
		var event map[string]json.RawMessage
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return err
		}
		eventType := rawMapString(event, "type")
		if eventType == "" {
			eventType = eventName
		}
		switch eventType {
		case "response.created", "response.in_progress":
			var response map[string]json.RawMessage
			if err := json.Unmarshal(event["response"], &response); err != nil {
				return protocolFieldError(eventType+".response", "anthropic_messages", "must be an object")
			}
			if id := rawMapString(response, "id"); id != "" {
				messageID = "msg_" + strings.TrimPrefix(id, "resp_")
			}
			if m := rawMapString(response, "model"); m != "" {
				responseModel = m
			}
			return ensureStarted()
		case "response.output_item.added":
			outputIndex := rawInt(event["output_index"])
			var item map[string]json.RawMessage
			if err := json.Unmarshal(event["item"], &item); err != nil {
				return protocolFieldError(fmt.Sprintf("output[%d]", outputIndex), "anthropic_messages", "item must be an object")
			}
			_, err := startBlock(outputIndex, item)
			return err
		case "response.content_part.added":
			return ensureStarted()
		case "response.output_text.delta", "response.refusal.delta":
			hasRefusal = hasRefusal || eventType == "response.refusal.delta"
			outputIndex := rawInt(event["output_index"])
			block, err := blockForDelta(outputIndex)
			if err != nil {
				return err
			}
			delta := rawMapContentString(event, "delta")
			block.text.WriteString(delta)
			return emit("content_block_delta", map[string]any{
				"index": block.blockIndex, "delta": map[string]any{"type": "text_delta", "text": delta},
			})
		case "response.function_call_arguments.delta":
			outputIndex := rawInt(event["output_index"])
			block := blocksByOutput[outputIndex]
			if block == nil {
				return protocolFieldError(fmt.Sprintf("output[%d]", outputIndex), "anthropic_messages", "function call delta before output_item.added")
			}
			delta := rawMapContentString(event, "delta")
			block.args.WriteString(delta)
			return emit("content_block_delta", map[string]any{
				"index": block.blockIndex, "delta": map[string]any{"type": "input_json_delta", "partial_json": delta},
			})
		case "response.reasoning_summary_text.delta":
			outputIndex := rawInt(event["output_index"])
			block, err := blockForDelta(outputIndex)
			if err != nil {
				return err
			}
			delta := rawMapContentString(event, "delta")
			block.text.WriteString(delta)
			return emit("content_block_delta", map[string]any{
				"index": block.blockIndex, "delta": map[string]any{"type": "thinking_delta", "thinking": delta},
			})
		case "response.output_item.done":
			outputIndex := rawInt(event["output_index"])
			block := blocksByOutput[outputIndex]
			if block == nil {
				var item map[string]json.RawMessage
				if err := json.Unmarshal(event["item"], &item); err != nil {
					return protocolFieldError(fmt.Sprintf("output[%d]", outputIndex), "anthropic_messages", "item must be an object")
				}
				var err error
				block, err = startBlock(outputIndex, item)
				if err != nil {
					return err
				}
			}
			var item map[string]json.RawMessage
			if err := json.Unmarshal(event["item"], &item); err == nil {
				if block.kind == "function_call" {
					if args := rawMapContentString(item, "arguments"); args != "" && block.args.Len() == 0 {
						block.args.WriteString(args)
						if err := emit("content_block_delta", map[string]any{
							"index": block.blockIndex, "delta": map[string]any{"type": "input_json_delta", "partial_json": args},
						}); err != nil {
							return err
						}
					}
				}
				if block.kind == "reasoning" {
					if sig := rawMapString(item, "encrypted_content"); sig != "" {
						block.signature.Reset()
						block.signature.WriteString(sig)
					}
				}
			}
			return closeBlock(block)
		case "response.content_part.done", "response.output_text.done", "response.refusal.done", "response.function_call_arguments.done", "response.reasoning_summary_part.added", "response.reasoning_summary_part.done", "response.reasoning_summary_text.done":
			return nil
		case "response.completed", "response.incomplete":
			var response map[string]json.RawMessage
			if err := json.Unmarshal(event["response"], &response); err != nil {
				return protocolFieldError(eventType+".response", "anthropic_messages", "must be an object")
			}
			for _, block := range order {
				if err := closeBlock(block); err != nil {
					return err
				}
			}
			if err := ensureStarted(); err != nil {
				return err
			}
			stopReason := "end_turn"
			if hasRefusal {
				stopReason = "refusal"
			}
			hasTool := false
			for _, block := range order {
				if block.kind == "function_call" {
					hasTool = true
				}
			}
			if hasTool {
				stopReason = "tool_use"
			}
			status := strings.ToLower(strings.TrimSpace(rawMapString(response, "status")))
			if status == "incomplete" || eventType == "response.incomplete" {
				if details, err := protocolObject(response["incomplete_details"], "incomplete_details", "anthropic_messages"); err == nil {
					switch rawMapString(details, "reason") {
					case "max_output_tokens":
						stopReason = "max_tokens"
					case "content_filter":
						stopReason = "refusal"
					}
				} else if !hasTool && !hasRefusal {
					stopReason = "max_tokens"
				}
			}
			usageMap := map[string]any{}
			if raw, ok := response["usage"]; ok {
				var decoded map[string]any
				if json.Unmarshal(raw, &decoded) == nil {
					usageMap = anthropicUsageFromResponsesMap(decoded)
				}
			}
			if err := emit("message_delta", map[string]any{
				"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
				"usage": usageMap,
			}); err != nil {
				return err
			}
			terminal = true
			return emit("message_stop", map[string]any{})
		case "response.failed", "error":
			message := string(event["error"])
			if message == "" {
				message = string(event["response"])
			}
			_ = emit("error", map[string]any{
				"error": map[string]any{"type": "upstream_error", "message": strings.TrimSpace(message)},
			})
			return fmt.Errorf("responses stream failed: %s", strings.TrimSpace(message))
		default:
			if strings.HasPrefix(eventType, "response.") {
				return protocolFieldError("event", "anthropic_messages", "unsupported Responses stream event %q", eventType)
			}
			return nil
		}
	})
	if err != nil {
		return err
	}
	if !terminal {
		return protocolFieldError("stream", "anthropic_messages", "Responses stream ended before a terminal event")
	}
	return nil
}

func anthropicUsageFromResponsesMap(usage map[string]any) map[string]any {
	input := anyInt(usage["input_tokens"])
	output := anyInt(usage["output_tokens"])
	out := map[string]any{"input_tokens": input, "output_tokens": output}
	if details, ok := usage["input_tokens_details"].(map[string]any); ok {
		if cached := anyInt(details["cached_tokens"]); cached > 0 {
			out["cache_read_input_tokens"] = cached
		}
		if write := anyInt(details["cache_write_tokens"]); write > 0 {
			out["cache_creation_input_tokens"] = write
		}
	}
	return out
}
