package minimaxcode

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type openAIDelta struct {
	Content   string
	Reasoning string
	ToolCalls []toolCallDelta
	Finish    string // non-empty when a finish reason is known
}

type toolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
	HasID     bool
	HasName   bool
}

type anthropicDecoder struct {
	sentRole         bool
	toolIndex        int
	toolIndexByBlock map[int]int
	finish           string
	usage            streamUsage
}

type streamUsage struct {
	promptTokens     int
	completionTokens int
	cacheReadTokens  int
	cacheWriteTokens int
	reasoningTokens  int
}

func newAnthropicDecoder() *anthropicDecoder { return &anthropicDecoder{toolIndex: -1} }

func (d *anthropicDecoder) observeUsage(raw any) {
	usage, ok := raw.(map[string]any)
	if !ok {
		return
	}
	if value := jsonIntValue(usage["input_tokens"]); value > 0 {
		d.usage.promptTokens = value
	}
	if value := jsonIntValue(usage["output_tokens"]); value > 0 {
		d.usage.completionTokens = value
	}
	if value := jsonIntValue(usage["cache_read_input_tokens"]); value > 0 {
		d.usage.cacheReadTokens = value
	}
	if value := jsonIntValue(usage["cache_creation_input_tokens"]); value > 0 {
		d.usage.cacheWriteTokens = value
	}
	if details, ok := usage["output_tokens_details"].(map[string]any); ok {
		if value := jsonIntValue(details["thinking_tokens"]); value > 0 {
			d.usage.reasoningTokens = value
		}
	}
}

func jsonIntValue(raw any) int {
	switch value := raw.(type) {
	case float64:
		return int(value)
	case int:
		return value
	case int64:
		return int(value)
	case json.Number:
		n, _ := value.Int64()
		return int(n)
	default:
		return 0
	}
}

func (d *anthropicDecoder) usageMap() map[string]any {
	if d.usage.promptTokens <= 0 && d.usage.completionTokens <= 0 {
		return nil
	}
	usage := map[string]any{
		"prompt_tokens":     d.usage.promptTokens,
		"completion_tokens": d.usage.completionTokens,
		"total_tokens":      d.usage.promptTokens + d.usage.completionTokens,
	}
	if d.usage.cacheReadTokens > 0 || d.usage.cacheWriteTokens > 0 {
		details := map[string]any{}
		if d.usage.cacheReadTokens > 0 {
			details["cached_tokens"] = d.usage.cacheReadTokens
		}
		if len(details) > 0 {
			usage["prompt_tokens_details"] = details
		}
		if d.usage.cacheWriteTokens > 0 {
			usage["cache_creation_input_tokens"] = d.usage.cacheWriteTokens
		}
	}
	if d.usage.reasoningTokens > 0 {
		usage["output_tokens_details"] = map[string]any{"reasoning_tokens": d.usage.reasoningTokens}
	}
	return usage
}

func stopReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return "stop"
	}
}

func (d *anthropicDecoder) frame(eventType string, payload string) ([]openAIDelta, bool, error) {
	var event map[string]any
	if json.Unmarshal([]byte(payload), &event) != nil {
		return nil, false, nil
	}
	kind := first(jsonStr(event, "type"), eventType)
	switch kind {
	case "message_start", "message":
		if message, ok := event["message"].(map[string]any); ok {
			d.observeUsage(message["usage"])
		}
		if d.sentRole {
			return nil, false, nil
		}
		d.sentRole = true
		return []openAIDelta{{}}, false, nil // role delta handled by chat layer
	case "content_block_start":
		block, _ := event["content_block"].(map[string]any)
		if jsonStr(block, "type") == "tool_use" {
			d.toolIndex++
			if d.toolIndexByBlock == nil {
				d.toolIndexByBlock = map[int]int{}
			}
			d.toolIndexByBlock[jsonIntValue(event["index"])] = d.toolIndex
			call := toolCallDelta{Index: d.toolIndex, ID: jsonStr(block, "id"), Name: jsonStr(block, "name"), HasID: true, HasName: true}
			if call.ID == "" {
				call.ID = newToolID()
			}
			return []openAIDelta{{ToolCalls: []toolCallDelta{call}}}, false, nil
		}
	case "content_block_delta":
		delta, _ := event["delta"].(map[string]any)
		switch jsonStr(delta, "type") {
		case "text_delta":
			if text := jsonStr(delta, "text"); text != "" {
				return []openAIDelta{{Content: text}}, false, nil
			}
		case "thinking_delta":
			if thinking := jsonStr(delta, "thinking"); thinking != "" {
				return []openAIDelta{{Reasoning: thinking}}, false, nil
			}
		case "input_json_delta":
			if partial := jsonStr(delta, "partial_json"); partial != "" {
				toolIndex := d.toolIndex
				if mapped, ok := d.toolIndexByBlock[jsonIntValue(event["index"])]; ok {
					toolIndex = mapped
				}
				call := toolCallDelta{Index: toolIndex, Arguments: partial}
				return []openAIDelta{{ToolCalls: []toolCallDelta{call}}}, false, nil
			}
		}
	case "message_delta":
		d.observeUsage(event["usage"])
		delta, _ := event["delta"].(map[string]any)
		if reason := jsonStr(delta, "stop_reason"); reason != "" {
			d.finish = stopReason(reason)
		}
	case "message_stop":
		finish := d.finish
		if finish == "" {
			finish = "stop"
		}
		return nil, true, nil
	case "error":
		errObject, _ := event["error"].(map[string]any)
		message := first(jsonStr(errObject, "message"), jsonStr(event, "message"), "minimaxcode stream error")
		kind := first(jsonStr(errObject, "type"), jsonStr(event, "type"), "stream_error")
		return nil, false, fmt.Errorf("minimaxcode stream: %s: %s", kind, message)
	}
	return nil, false, nil
}

func readAnthropicSSE(src io.Reader, handle func(eventType, data string) (done bool, err error)) error {
	reader := bufio.NewReaderSize(src, 64<<10)
	var eventType string
	var dataLines []string
	dispatch := func() (bool, error) {
		if eventType == "" && len(dataLines) == 0 {
			return false, nil
		}
		payload := strings.Join(dataLines, "\n")
		event, data := eventType, payload
		eventType, dataLines = "", nil
		if strings.TrimSpace(payload) == "" {
			return false, nil
		}
		return handle(event, data)
	}
	for {
		line, err := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			done, handleErr := dispatch()
			if handleErr != nil {
				return handleErr
			}
			if done {
				return nil
			}
		} else if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
		if err != nil {
			if err == io.EOF {
				_, handleErr := dispatch()
				return handleErr
			}
			return err
		}
	}
}
