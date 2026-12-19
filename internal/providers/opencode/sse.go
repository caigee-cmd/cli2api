package opencode

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

type streamDelta struct {
	content   string
	reasoning string
	tools     []toolDelta
	role      bool
}

type toolDelta struct {
	index   int
	id      string
	name    string
	args    string
	hasID   bool
	nameSet bool
}

type streamUsage struct {
	prompt     int
	completion int
	cacheRead  int
	present    bool
}

func translateStream(dst io.Writer, src io.Reader, protocol, model string) error {
	switch protocol {
	case protoAnthropic:
		return writeOpenAIStream(dst, src, model, decodeAnthropic)
	case protoResponses:
		return writeOpenAIStream(dst, src, model, decodeResponses)
	default:
		_, err := io.Copy(dst, src)
		return err
	}
}

type frameDecoder func(eventType, payload string, state *decodeState) ([]streamDelta, bool, error)

type decodeState struct {
	finish     string
	usage      streamUsage
	toolIndex  int
	toolByID   map[string]int
	sentRole   bool
	sawTool    bool
	toolNamed  map[int]bool
	toolArgued map[int]bool
	toolDone   map[int]bool
	blockTool  map[int]int
}

func writeOpenAIStream(dst io.Writer, src io.Reader, model string, decode frameDecoder) error {
	state := &decodeState{toolIndex: -1, toolByID: map[string]int{}}
	id := newID("chatcmpl-")
	created := time.Now().Unix()
	emit := func(delta map[string]any, finish any, usage map[string]any) error {
		choice := map[string]any{"index": 0, "delta": delta}
		if finish != nil && finish != "" {
			choice["finish_reason"] = finish
		}
		chunk := map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created,
			"model": model, "choices": []any{choice},
		}
		if usage != nil {
			chunk["usage"] = usage
		}
		raw, err := json.Marshal(chunk)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(dst, "data: %s\n\n", raw)
		return err
	}
	err := readSSE(src, func(eventType, data string) (bool, error) {
		deltas, done, err := decode(eventType, data, state)
		if err != nil {
			return false, err
		}
		for _, delta := range deltas {
			out := map[string]any{}
			if delta.role && !state.sentRole {
				out["role"] = "assistant"
				state.sentRole = true
			}
			if delta.content != "" {
				out["content"] = delta.content
			}
			if delta.reasoning != "" {
				out["reasoning_content"] = delta.reasoning
			}
			if len(delta.tools) > 0 {
				state.sawTool = true
				calls := make([]any, 0, len(delta.tools))
				for _, call := range delta.tools {
					function := map[string]any{}
					if call.nameSet {
						function["name"] = call.name
					}
					if call.args != "" {
						function["arguments"] = call.args
					}
					entry := map[string]any{"index": call.index, "type": "function", "function": function}
					if call.hasID {
						entry["id"] = call.id
					}
					calls = append(calls, entry)
				}
				out["tool_calls"] = calls
			}
			if len(out) == 0 {
				continue
			}
			if err := emit(out, nil, nil); err != nil {
				return false, err
			}
		}
		return done, nil
	})
	if err != nil && err != io.EOF {
		return err
	}
	finish := state.finish
	// A tool call that ended "normally" must be tool_calls. length and
	// content_filter stay as they are; clients that only read finish_reason
	// otherwise treat the call as plain text.
	if state.sawTool && (finish == "" || finish == "stop") {
		finish = "tool_calls"
	}
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	if err := emit(map[string]any{}, finish, state.usage.asMap()); err != nil {
		return err
	}
	_, err = io.WriteString(dst, "data: [DONE]\n\n")
	return err
}

func (u streamUsage) asMap() map[string]any {
	if u.prompt <= 0 && u.completion <= 0 && u.cacheRead <= 0 {
		return nil
	}
	usage := map[string]any{
		"prompt_tokens":     u.prompt,
		"completion_tokens": u.completion,
		"total_tokens":      u.prompt + u.completion,
	}
	if u.cacheRead > 0 {
		usage["prompt_tokens_details"] = map[string]any{"cached_tokens": u.cacheRead}
	}
	return usage
}

// anthropicTextDeltaPayload / anthropicThinkingDeltaPayload are cheap gates
// before a full map unmarshal (same pattern as MiniMax). Text and thinking
// deltas are the bulk of a chat stream; they only need the plain delta string.
func anthropicTextDeltaPayload(payload string) bool {
	return strings.Contains(payload, `"type":"text_delta"`) ||
		strings.Contains(payload, `"type": "text_delta"`)
}

func anthropicThinkingDeltaPayload(payload string) bool {
	return strings.Contains(payload, `"type":"thinking_delta"`) ||
		strings.Contains(payload, `"type": "thinking_delta"`)
}

func anthropicPlainTextDelta(payload string) (string, bool) {
	var envelope struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}
	if json.Unmarshal([]byte(payload), &envelope) != nil {
		return "", false
	}
	if envelope.Type != "" && envelope.Type != "content_block_delta" {
		return "", false
	}
	if envelope.Delta.Type != "text_delta" || envelope.Delta.Text == "" {
		return "", false
	}
	return envelope.Delta.Text, true
}

func anthropicPlainThinkingDelta(payload string) (string, bool) {
	var envelope struct {
		Type  string `json:"type"`
		Delta struct {
			Type     string `json:"type"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
	}
	if json.Unmarshal([]byte(payload), &envelope) != nil {
		return "", false
	}
	if envelope.Type != "" && envelope.Type != "content_block_delta" {
		return "", false
	}
	if envelope.Delta.Type != "thinking_delta" || envelope.Delta.Thinking == "" {
		return "", false
	}
	return envelope.Delta.Thinking, true
}

func decodeAnthropic(eventType, payload string, state *decodeState) ([]streamDelta, bool, error) {
	if eventType == "" || eventType == "content_block_delta" {
		if anthropicTextDeltaPayload(payload) {
			if text, ok := anthropicPlainTextDelta(payload); ok {
				return []streamDelta{{content: text}}, false, nil
			}
		}
		if anthropicThinkingDeltaPayload(payload) {
			if thinking, ok := anthropicPlainThinkingDelta(payload); ok {
				return []streamDelta{{reasoning: thinking}}, false, nil
			}
		}
	}
	var event map[string]any
	if json.Unmarshal([]byte(payload), &event) != nil {
		return nil, false, nil
	}
	kind := jsonString(event, "type")
	if kind == "" {
		kind = eventType
	}
	switch kind {
	case "message_start":
		if message, ok := event["message"].(map[string]any); ok {
			state.observeAnthropicUsage(message["usage"])
		}
		return []streamDelta{{role: true}}, false, nil
	case "content_block_start":
		block, _ := event["content_block"].(map[string]any)
		if jsonString(block, "type") != "tool_use" {
			return nil, false, nil
		}
		state.toolIndex++
		state.rememberBlock(event, state.toolIndex)
		id := jsonString(block, "id")
		if id == "" {
			id = newID("toolu_")
		}
		return []streamDelta{{tools: []toolDelta{{
			index: state.toolIndex, id: id, name: jsonString(block, "name"), hasID: true, nameSet: true,
		}}}}, false, nil
	case "content_block_delta":
		delta, _ := event["delta"].(map[string]any)
		switch jsonString(delta, "type") {
		case "text_delta":
			if text := jsonString(delta, "text"); text != "" {
				return []streamDelta{{content: text}}, false, nil
			}
		case "thinking_delta":
			if text := jsonString(delta, "thinking"); text != "" {
				return []streamDelta{{reasoning: text}}, false, nil
			}
		case "input_json_delta":
			index := state.toolForBlock(event)
			if partial := jsonString(delta, "partial_json"); partial != "" && index >= 0 {
				return []streamDelta{{tools: []toolDelta{{index: index, args: partial}}}}, false, nil
			}
		}
	case "message_delta":
		state.observeAnthropicUsage(event["usage"])
		delta, _ := event["delta"].(map[string]any)
		if reason := jsonString(delta, "stop_reason"); reason != "" {
			state.finish = anthropicStop(reason)
		}
	case "message_stop":
		return nil, true, nil
	case "error":
		errObject, _ := event["error"].(map[string]any)
		message := firstNonEmpty(jsonString(errObject, "message"), jsonString(event, "message"), "opencode stream error")
		return nil, false, fmt.Errorf("opencode stream: %s", message)
	}
	return nil, false, nil
}

// responsesTextDeltaPayload / responsesReasoningDeltaPayload are cheap gates
// before a full map unmarshal (same pattern as Codex/Meta). Plain content and
// reasoning deltas only need the typed `delta` string.
func responsesTextDeltaPayload(payload string) bool {
	return strings.Contains(payload, `"type":"response.output_text.delta"`) ||
		strings.Contains(payload, `"type": "response.output_text.delta"`)
}

func responsesReasoningDeltaPayload(payload string) bool {
	return strings.Contains(payload, `"type":"response.reasoning_summary_text.delta"`) ||
		strings.Contains(payload, `"type": "response.reasoning_summary_text.delta"`) ||
		strings.Contains(payload, `"type":"response.reasoning_text.delta"`) ||
		strings.Contains(payload, `"type": "response.reasoning_text.delta"`)
}

func responsesPlainDelta(payload string) (string, bool) {
	var envelope struct {
		Delta string `json:"delta"`
	}
	if json.Unmarshal([]byte(payload), &envelope) != nil {
		return "", false
	}
	return envelope.Delta, true
}

func decodeResponses(eventType, payload string, state *decodeState) ([]streamDelta, bool, error) {
	if responsesTextDeltaPayload(payload) || eventType == "response.output_text.delta" {
		if d, ok := responsesPlainDelta(payload); ok && d != "" {
			return []streamDelta{{content: d}}, false, nil
		}
	}
	if responsesReasoningDeltaPayload(payload) ||
		eventType == "response.reasoning_summary_text.delta" ||
		eventType == "response.reasoning_text.delta" {
		if d, ok := responsesPlainDelta(payload); ok && d != "" {
			return []streamDelta{{reasoning: d}}, false, nil
		}
	}
	var event map[string]any
	if json.Unmarshal([]byte(payload), &event) != nil {
		return nil, false, nil
	}
	kind := jsonString(event, "type")
	if kind == "" {
		kind = eventType
	}
	switch kind {
	case "response.output_text.delta":
		if text := jsonString(event, "delta"); text != "" {
			return []streamDelta{{content: text}}, false, nil
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if text := jsonString(event, "delta"); text != "" {
			return []streamDelta{{reasoning: text}}, false, nil
		}
	case "response.output_item.added", "response.output_item.done":
		item, _ := event["item"].(map[string]any)
		if jsonString(item, "type") != "function_call" {
			return nil, false, nil
		}
		mode := "open"
		if kind == "response.output_item.done" {
			mode = "done"
		}
		id := firstNonEmpty(responsePublicID(item, event), jsonString(item, "id"))
		return state.oneTool(state.bindTool(responseToolKeys(event, item)...), id, jsonString(item, "name"), jsonString(item, "arguments"), mode), false, nil
	case "response.function_call_arguments.delta":
		partial := jsonString(event, "delta")
		if partial == "" {
			return nil, false, nil
		}
		return state.oneTool(state.bindTool(responseToolKeys(event, nil)...), "", "", partial, "delta"), false, nil
	case "response.function_call_arguments.done":
		return state.oneTool(state.bindTool(responseToolKeys(event, nil)...), responsePublicID(nil, event), jsonString(event, "name"), jsonString(event, "arguments"), "done"), false, nil
	case "response.completed":
		state.observeResponsesUsage(event["response"])
		// Pass-through: do not invent finish_reason "stop" when Responses omits it.
		return state.completedFunctionCalls(event), true, nil
	case "response.incomplete":
		// Intentional semantic map: Responses incomplete ↔ Chat "length"
		// (gateway maps "length" back to response.incomplete).
		state.finish = "length"
		state.observeResponsesUsage(event["response"])
		return state.completedFunctionCalls(event), true, nil
	case "response.failed", "error":
		message := jsonString(event, "message")
		if errObject, ok := event["error"].(map[string]any); ok {
			message = firstNonEmpty(jsonString(errObject, "message"), message)
		}
		if response, ok := event["response"].(map[string]any); ok {
			if errObject, ok := response["error"].(map[string]any); ok {
				message = firstNonEmpty(jsonString(errObject, "message"), message)
			}
		}
		if message == "" {
			message = "opencode stream error"
		}
		return nil, false, fmt.Errorf("opencode stream: %s", message)
	}
	return nil, false, nil
}

// bindTool keeps one OpenAI tool index for a Responses call. output_index,
// item id, and call_id arrive on different events and must share that index,
// otherwise argument deltas land on a second empty call.
func (s *decodeState) bindTool(keys ...string) int {
	if s.toolByID == nil {
		s.toolByID = map[string]int{}
	}
	usable := make([]string, 0, len(keys))
	index := -1
	for _, key := range keys {
		if key == "" {
			continue
		}
		usable = append(usable, key)
		if found, ok := s.toolByID[key]; ok && index < 0 {
			index = found
		}
	}
	if index < 0 {
		if len(usable) == 0 && s.toolIndex >= 0 {
			return s.toolIndex
		}
		s.toolIndex++
		index = s.toolIndex
	}
	for _, key := range usable {
		s.toolByID[key] = index
	}
	return index
}

func (s *decodeState) rememberBlock(event map[string]any, toolIndex int) {
	n, ok := jsonIntOK(event["index"])
	if !ok {
		return
	}
	if s.blockTool == nil {
		s.blockTool = map[int]int{}
	}
	s.blockTool[n] = toolIndex
}

func (s *decodeState) toolForBlock(event map[string]any) int {
	if n, ok := jsonIntOK(event["index"]); ok && s.blockTool != nil {
		if index, found := s.blockTool[n]; found {
			return index
		}
	}
	return s.toolIndex
}

func responseToolKeys(event, item map[string]any) []string {
	keys := make([]string, 0, 4)
	if event != nil {
		if n, ok := jsonIntOK(event["output_index"]); ok {
			keys = append(keys, fmt.Sprintf("out:%d", n))
		}
		if id := jsonString(event, "item_id"); id != "" {
			keys = append(keys, "item:"+id)
		}
		if id := jsonString(event, "call_id"); id != "" {
			keys = append(keys, "call:"+id)
		}
	}
	if item != nil {
		if id := jsonString(item, "id"); id != "" {
			keys = append(keys, "item:"+id)
		}
		if id := jsonString(item, "call_id"); id != "" {
			keys = append(keys, "call:"+id)
		}
	}
	return keys
}

func responsePublicID(item, event map[string]any) string {
	if item != nil {
		if id := jsonString(item, "call_id"); id != "" {
			return id
		}
	}
	if event != nil {
		if id := jsonString(event, "call_id"); id != "" {
			return id
		}
	}
	return ""
}

func (s *decodeState) oneTool(index int, id, name, args, mode string) []streamDelta {
	call, ok := s.announceTool(index, id, name, args, mode)
	if !ok {
		return nil
	}
	return []streamDelta{{tools: []toolDelta{call}}}
}

// announceTool emits the next OpenAI tool delta. Delta events append
// fragments. A later done or completed snapshot supplies the full arguments
// only when no fragment arrived, so the client does not see them twice.
func (s *decodeState) announceTool(index int, id, name, args, mode string) (toolDelta, bool) {
	if s.toolNamed == nil {
		s.toolNamed = map[int]bool{}
	}
	if s.toolArgued == nil {
		s.toolArgued = map[int]bool{}
	}
	if s.toolDone == nil {
		s.toolDone = map[int]bool{}
	}
	call := toolDelta{index: index}
	send := false
	if mode == "delta" {
		if args != "" && !s.toolDone[index] {
			call.args = args
			s.toolArgued[index] = true
			send = true
		}
	} else if !s.toolNamed[index] && (id != "" || name != "") {
		if id != "" {
			call.id = id
			call.hasID = true
		}
		if name != "" {
			call.name = name
			call.nameSet = true
		}
		s.toolNamed[index] = true
		send = true
	}
	if mode != "delta" && args != "" && !s.toolArgued[index] {
		call.args = args
		s.toolArgued[index] = true
		s.toolDone[index] = true
		send = true
	}
	if !send {
		return toolDelta{}, false
	}
	s.sawTool = true
	return call, true
}

func (s *decodeState) completedFunctionCalls(event map[string]any) []streamDelta {
	response, _ := event["response"].(map[string]any)
	output, _ := response["output"].([]any)
	calls := make([]toolDelta, 0, len(output))
	for _, raw := range output {
		item, ok := raw.(map[string]any)
		if !ok || jsonString(item, "type") != "function_call" {
			continue
		}
		id := responsePublicID(item, nil)
		if id == "" {
			id = jsonString(item, "id")
		}
		call, ok := s.announceTool(s.bindTool(responseToolKeys(nil, item)...), id, jsonString(item, "name"), jsonString(item, "arguments"), "done")
		if ok {
			calls = append(calls, call)
		}
	}
	if len(calls) == 0 {
		return nil
	}
	return []streamDelta{{tools: calls}}
}

func (s *decodeState) observeAnthropicUsage(raw any) {
	usage, ok := raw.(map[string]any)
	if !ok {
		return
	}
	if value := jsonInt(usage["input_tokens"]); value > 0 {
		s.usage.prompt = value
	}
	if value := jsonInt(usage["output_tokens"]); value > 0 {
		s.usage.completion = value
	}
	if value := jsonInt(usage["cache_read_input_tokens"]); value > 0 {
		s.usage.cacheRead = value
	}
}

func (s *decodeState) observeResponsesUsage(raw any) {
	response, ok := raw.(map[string]any)
	if !ok {
		return
	}
	usage, ok := response["usage"].(map[string]any)
	if !ok {
		return
	}
	if value := jsonInt(usage["input_tokens"]); value > 0 {
		s.usage.prompt = value
	}
	if value := jsonInt(usage["output_tokens"]); value > 0 {
		s.usage.completion = value
	}
	if details, ok := usage["input_tokens_details"].(map[string]any); ok {
		if value := jsonInt(details["cached_tokens"]); value > 0 {
			s.usage.cacheRead = value
		}
	}
}

func anthropicStop(reason string) string {
	switch reason {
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

func jsonString(obj map[string]any, key string) string {
	if obj == nil {
		return ""
	}
	value, _ := obj[key].(string)
	return value
}

func jsonInt(raw any) int {
	n, ok := jsonIntOK(raw)
	if !ok {
		return 0
	}
	return n
}

func jsonIntOK(raw any) (int, bool) {
	switch value := raw.(type) {
	case float64:
		return int(value), true
	case int:
		return value, true
	case json.Number:
		n, err := value.Int64()
		return int(n), err == nil
	default:
		return 0, false
	}
}

func readSSE(src io.Reader, handle func(eventType, data string) (bool, error)) error {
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

type sseAggregate struct {
	content   strings.Builder
	reasoning strings.Builder
	tools     map[int]*collectedTool
	order     []int
	usage     streamUsage
	finish    string
}

type collectedTool struct {
	id   string
	name string
	args strings.Builder
}

func collectChatSSE(body io.Reader, model string) (providers.ChatOutcome, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 16<<20))
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	// Pass-through: leave finish empty until an upstream chunk sets it.
	agg := &sseAggregate{tools: map[int]*collectedTool{}}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if len(chunk.Usage) > 0 && string(chunk.Usage) != "null" {
			var usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				PromptDetails    struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			}
			if json.Unmarshal(chunk.Usage, &usage) == nil {
				// Pass-through: only label usage.source when upstream sent usage.
				agg.usage.present = true
				agg.usage.prompt = usage.PromptTokens
				agg.usage.completion = usage.CompletionTokens
				agg.usage.cacheRead = usage.PromptDetails.CachedTokens
			}
		}
		for _, choice := range chunk.Choices {
			agg.content.WriteString(choice.Delta.Content)
			agg.reasoning.WriteString(choice.Delta.ReasoningContent)
			if choice.FinishReason != "" {
				agg.finish = choice.FinishReason
			}
			for _, call := range choice.Delta.ToolCalls {
				state := agg.tools[call.Index]
				if state == nil {
					state = &collectedTool{}
					agg.tools[call.Index] = state
					agg.order = append(agg.order, call.Index)
				}
				if call.ID != "" {
					state.id = call.ID
				}
				if call.Function.Name != "" {
					state.name = call.Function.Name
				}
				state.args.WriteString(call.Function.Arguments)
			}
		}
	}
	outcome := providers.ChatOutcome{
		Model:        model,
		Content:      agg.content.String(),
		Reasoning:    agg.reasoning.String(),
		FinishReason: agg.finish,
	}
	if agg.usage.present {
		outcome.UsageSource = "upstream"
		outcome.PromptTokens = agg.usage.prompt
		outcome.CompletionTokens = agg.usage.completion
	}
	if agg.usage.cacheRead > 0 {
		cached := agg.usage.cacheRead
		outcome.CacheReadTokens = &cached
	}
	if len(agg.order) > 0 {
		calls := make([]map[string]any, 0, len(agg.order))
		for _, index := range agg.order {
			state := agg.tools[index]
			calls = append(calls, map[string]any{
				"id":   state.id,
				"type": "function",
				"function": map[string]any{
					"name":      state.name,
					"arguments": state.args.String(),
				},
			})
		}
		encoded, err := json.Marshal(calls)
		if err != nil {
			return providers.ChatOutcome{}, err
		}
		outcome.ToolCalls = encoded
	}
	return outcome, nil
}

func jsonCompletionToSSE(raw []byte, model string) ([]byte, error) {
	var completion struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &completion); err != nil {
		return nil, newProviderError(502, string(raw))
	}
	if completion.Error != nil && completion.Error.Message != "" {
		return nil, newProviderError(502, completion.Error.Message)
	}
	var buf strings.Builder
	id := "chatcmpl-opencode"
	created := time.Now().Unix()
	write := func(delta map[string]any, finish string, usage map[string]any) {
		choice := map[string]any{"index": 0, "delta": delta}
		if finish != "" {
			choice["finish_reason"] = finish
		}
		chunk := map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created,
			"model": model, "choices": []any{choice},
		}
		if usage != nil {
			chunk["usage"] = usage
		}
		encoded, _ := json.Marshal(chunk)
		buf.WriteString("data: ")
		buf.Write(encoded)
		buf.WriteString("\n\n")
	}
	if len(completion.Choices) == 0 {
		// Pass-through: omit invented finish_reason when upstream returned no choice.
		write(map[string]any{"role": "assistant"}, "", nil)
		buf.WriteString("data: [DONE]\n\n")
		return []byte(buf.String()), nil
	}
	choice := completion.Choices[0]
	delta := map[string]any{"role": "assistant"}
	if choice.Message.Content != "" {
		delta["content"] = choice.Message.Content
	}
	if choice.Message.ReasoningContent != "" {
		delta["reasoning_content"] = choice.Message.ReasoningContent
	}
	if len(choice.Message.ToolCalls) > 0 {
		calls := make([]any, 0, len(choice.Message.ToolCalls))
		for i, call := range choice.Message.ToolCalls {
			calls = append(calls, map[string]any{
				"index": i,
				"id":    call.ID,
				"type":  "function",
				"function": map[string]any{
					"name":      call.Function.Name,
					"arguments": call.Function.Arguments,
				},
			})
		}
		delta["tool_calls"] = calls
	}
	finish := choice.FinishReason
	if len(choice.Message.ToolCalls) > 0 && (finish == "" || finish == "stop") {
		finish = "tool_calls"
	}
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	var usage map[string]any
	if completion.Usage.PromptTokens > 0 || completion.Usage.CompletionTokens > 0 {
		usage = map[string]any{
			"prompt_tokens":     completion.Usage.PromptTokens,
			"completion_tokens": completion.Usage.CompletionTokens,
			"total_tokens":      completion.Usage.PromptTokens + completion.Usage.CompletionTokens,
		}
	}
	write(delta, finish, usage)
	buf.WriteString("data: [DONE]\n\n")
	return []byte(buf.String()), nil
}
