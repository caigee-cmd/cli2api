package translate

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// RelayUpstreamStream turns one upstream SSE dialect into OpenAI chat
// completions deltas in a single hop. The OpenAI protocol is copied unchanged;
// Anthropic and Responses are decoded and re-emitted. Prefer
// AnthropicSSEToOpenAIChat / ResponsesSSEToOpenAIChat at call sites that know
// the dialect; do not collect into ChatOutcome and rebuild when this path works.
func RelayUpstreamStream(dst io.Writer, src io.Reader, protocol UpstreamProtocol, model string) error {
	switch protocol {
	case UpstreamAnthropic:
		return writeOpenAIChatStream(dst, src, model, decodeUpstreamAnthropic)
	case UpstreamResponses:
		return writeOpenAIChatStream(dst, src, model, decodeUpstreamResponses)
	default:
		// Custom API handles OpenAI upstreams in its own chat path, so this
		// branch is unused there; it stays as a pass-through for callers that
		// already hold an OpenAI-shaped stream.
		_, err := io.Copy(dst, src)
		return err
	}
}

type upstreamFrameDecoder func(eventType, payload string, state *upstreamDecodeState) ([]upstreamDelta, bool, error)

type upstreamDelta struct {
	content   string
	reasoning string
	refusal   string
	tools     []upstreamToolDelta
	role      bool
}

type upstreamToolDelta struct {
	index   int
	id      string
	name    string
	args    string
	hasID   bool
	nameSet bool
}

type upstreamUsage struct {
	prompt     int
	completion int
	cacheRead  int
}

type upstreamDecodeState struct {
	finish     string
	usage      upstreamUsage
	toolIndex  int
	toolByID   map[string]int
	sentRole   bool
	sawTool    bool
	toolNamed  map[int]bool
	toolArgued map[int]bool
	toolDone   map[int]bool
	blockTool  map[int]int
}

func writeOpenAIChatStream(dst io.Writer, src io.Reader, model string, decode upstreamFrameDecoder) error {
	state := &upstreamDecodeState{toolIndex: -1, toolByID: map[string]int{}}
	id := upstreamNewID("chatcmpl-")
	created := time.Now().Unix()
	sawTerminal := false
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
	err := readUpstreamSSE(src, func(eventType, data string) (bool, error) {
		deltas, done, err := decode(eventType, data, state)
		if err != nil {
			return false, err
		}
		if done {
			sawTerminal = true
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
			if delta.refusal != "" {
				out["refusal"] = delta.refusal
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
	if !sawTerminal {
		return io.ErrUnexpectedEOF
	}
	finish := state.finish
	// A tool call that ended "normally" must be tool_calls. length and
	// content_filter stay as they are; clients that only read finish_reason
	// otherwise treat the call as plain text.
	if state.sawTool && (finish == "" || finish == "stop") {
		finish = "tool_calls"
	}
	// Prefer omit when upstream never supplied a terminal reason. Inventing
	// "stop" on Anthropic message_stop / Responses response.completed made
	// clients treat truncated or reason-less streams as clean completions.
	var finishAny any
	if finish != "" {
		finishAny = finish
	}
	if err := emit(map[string]any{}, finishAny, state.usage.asMap()); err != nil {
		return err
	}
	_, err = io.WriteString(dst, "data: [DONE]\n\n")
	return err
}

func (u upstreamUsage) asMap() map[string]any {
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

func decodeUpstreamAnthropic(eventType, payload string, state *upstreamDecodeState) ([]upstreamDelta, bool, error) {
	var event map[string]any
	if json.Unmarshal([]byte(payload), &event) != nil {
		return nil, false, nil
	}
	kind := upstreamJSONString(event, "type")
	if kind == "" {
		kind = eventType
	}
	switch kind {
	case "message_start":
		if message, ok := event["message"].(map[string]any); ok {
			state.observeAnthropicUsage(message["usage"])
		}
		return []upstreamDelta{{role: true}}, false, nil
	case "content_block_start":
		block, _ := event["content_block"].(map[string]any)
		if upstreamJSONString(block, "type") != "tool_use" {
			return nil, false, nil
		}
		state.toolIndex++
		state.rememberBlock(event, state.toolIndex)
		id := upstreamJSONString(block, "id")
		if id == "" {
			id = upstreamNewID("toolu_")
		}
		return []upstreamDelta{{tools: []upstreamToolDelta{{
			index: state.toolIndex, id: id, name: upstreamJSONString(block, "name"), hasID: true, nameSet: true,
		}}}}, false, nil
	case "content_block_delta":
		delta, _ := event["delta"].(map[string]any)
		switch upstreamJSONString(delta, "type") {
		case "text_delta":
			if text := upstreamJSONString(delta, "text"); text != "" {
				return []upstreamDelta{{content: text}}, false, nil
			}
		case "thinking_delta":
			if text := upstreamJSONString(delta, "thinking"); text != "" {
				return []upstreamDelta{{reasoning: text}}, false, nil
			}
		case "input_json_delta":
			index := state.toolForBlock(event)
			if partial := upstreamJSONString(delta, "partial_json"); partial != "" && index >= 0 {
				return []upstreamDelta{{tools: []upstreamToolDelta{{index: index, args: partial}}}}, false, nil
			}
		}
	case "message_delta":
		state.observeAnthropicUsage(event["usage"])
		delta, _ := event["delta"].(map[string]any)
		if reason := upstreamJSONString(delta, "stop_reason"); reason != "" {
			state.finish = upstreamAnthropicStop(reason)
		}
	case "message_stop":
		return nil, true, nil
	case "error":
		errObject, _ := event["error"].(map[string]any)
		message := upstreamFirstNonEmpty(upstreamJSONString(errObject, "message"), upstreamJSONString(event, "message"), "upstream stream error")
		return nil, false, fmt.Errorf("upstream stream: %s", message)
	}
	return nil, false, nil
}

func decodeUpstreamResponses(eventType, payload string, state *upstreamDecodeState) ([]upstreamDelta, bool, error) {
	var event map[string]any
	if json.Unmarshal([]byte(payload), &event) != nil {
		return nil, false, nil
	}
	kind := upstreamJSONString(event, "type")
	if kind == "" {
		kind = eventType
	}
	switch kind {
	case "response.output_text.delta":
		if text := upstreamJSONString(event, "delta"); text != "" {
			return []upstreamDelta{{content: text}}, false, nil
		}
	case "response.refusal.delta":
		if text := upstreamJSONString(event, "delta"); text != "" {
			return []upstreamDelta{{refusal: text}}, false, nil
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if text := upstreamJSONString(event, "delta"); text != "" {
			return []upstreamDelta{{reasoning: text}}, false, nil
		}
	case "response.output_item.added", "response.output_item.done":
		item, _ := event["item"].(map[string]any)
		if upstreamJSONString(item, "type") != "function_call" {
			return nil, false, nil
		}
		mode := "open"
		if kind == "response.output_item.done" {
			mode = "done"
		}
		id := upstreamFirstNonEmpty(upstreamResponsePublicID(item, event), upstreamJSONString(item, "id"))
		return state.oneTool(state.bindTool(upstreamResponseToolKeys(event, item)...), id, upstreamJSONString(item, "name"), upstreamJSONString(item, "arguments"), mode), false, nil
	case "response.function_call_arguments.delta":
		partial := upstreamJSONString(event, "delta")
		if partial == "" {
			return nil, false, nil
		}
		return state.oneTool(state.bindTool(upstreamResponseToolKeys(event, nil)...), "", "", partial, "delta"), false, nil
	case "response.function_call_arguments.done":
		return state.oneTool(state.bindTool(upstreamResponseToolKeys(event, nil)...), upstreamResponsePublicID(nil, event), upstreamJSONString(event, "name"), upstreamJSONString(event, "arguments"), "done"), false, nil
	case "response.completed":
		state.observeResponsesUsage(event["response"])
		// Do not invent finish_reason "stop"; writeOpenAIChatStream omits when
		// empty (tool_calls still wins when sawTool).
		return state.completedFunctionCalls(event), true, nil
	case "response.incomplete":
		state.finish = "length"
		if response, ok := event["response"].(map[string]any); ok {
			if details, ok := response["incomplete_details"].(map[string]any); ok &&
				upstreamJSONString(details, "reason") == "content_filter" {
				state.finish = "content_filter"
			}
		}
		state.observeResponsesUsage(event["response"])
		return state.completedFunctionCalls(event), true, nil
	case "response.failed", "error":
		message := upstreamJSONString(event, "message")
		if errObject, ok := event["error"].(map[string]any); ok {
			message = upstreamFirstNonEmpty(upstreamJSONString(errObject, "message"), message)
		}
		if response, ok := event["response"].(map[string]any); ok {
			if errObject, ok := response["error"].(map[string]any); ok {
				message = upstreamFirstNonEmpty(upstreamJSONString(errObject, "message"), message)
			}
		}
		if message == "" {
			message = "upstream stream error"
		}
		return nil, false, fmt.Errorf("upstream stream: %s", message)
	}
	return nil, false, nil
}

// bindTool keeps one OpenAI tool index for a Responses call. output_index,
// item id, and call_id arrive on different events and must share that index,
// otherwise argument deltas land on a second empty call.
func (s *upstreamDecodeState) bindTool(keys ...string) int {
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

func (s *upstreamDecodeState) rememberBlock(event map[string]any, toolIndex int) {
	n, ok := upstreamJSONIntOK(event["index"])
	if !ok {
		return
	}
	if s.blockTool == nil {
		s.blockTool = map[int]int{}
	}
	s.blockTool[n] = toolIndex
}

func (s *upstreamDecodeState) toolForBlock(event map[string]any) int {
	if n, ok := upstreamJSONIntOK(event["index"]); ok && s.blockTool != nil {
		if index, found := s.blockTool[n]; found {
			return index
		}
	}
	return s.toolIndex
}

func upstreamResponseToolKeys(event, item map[string]any) []string {
	keys := make([]string, 0, 4)
	if event != nil {
		if n, ok := upstreamJSONIntOK(event["output_index"]); ok {
			keys = append(keys, fmt.Sprintf("out:%d", n))
		}
		if id := upstreamJSONString(event, "item_id"); id != "" {
			keys = append(keys, "item:"+id)
		}
		if id := upstreamJSONString(event, "call_id"); id != "" {
			keys = append(keys, "call:"+id)
		}
	}
	if item != nil {
		if id := upstreamJSONString(item, "id"); id != "" {
			keys = append(keys, "item:"+id)
		}
		if id := upstreamJSONString(item, "call_id"); id != "" {
			keys = append(keys, "call:"+id)
		}
	}
	return keys
}

func upstreamResponsePublicID(item, event map[string]any) string {
	if item != nil {
		if id := upstreamJSONString(item, "call_id"); id != "" {
			return id
		}
	}
	if event != nil {
		if id := upstreamJSONString(event, "call_id"); id != "" {
			return id
		}
	}
	return ""
}

func (s *upstreamDecodeState) oneTool(index int, id, name, args, mode string) []upstreamDelta {
	call, ok := s.announceTool(index, id, name, args, mode)
	if !ok {
		return nil
	}
	return []upstreamDelta{{tools: []upstreamToolDelta{call}}}
}

// announceTool emits the next OpenAI tool delta. Delta events append
// fragments. A later done or completed snapshot supplies the full arguments
// only when no fragment arrived, so the client does not see them twice.
func (s *upstreamDecodeState) announceTool(index int, id, name, args, mode string) (upstreamToolDelta, bool) {
	if s.toolNamed == nil {
		s.toolNamed = map[int]bool{}
	}
	if s.toolArgued == nil {
		s.toolArgued = map[int]bool{}
	}
	if s.toolDone == nil {
		s.toolDone = map[int]bool{}
	}
	call := upstreamToolDelta{index: index}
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
		return upstreamToolDelta{}, false
	}
	s.sawTool = true
	return call, true
}

func (s *upstreamDecodeState) completedFunctionCalls(event map[string]any) []upstreamDelta {
	response, _ := event["response"].(map[string]any)
	output, _ := response["output"].([]any)
	calls := make([]upstreamToolDelta, 0, len(output))
	for _, raw := range output {
		item, ok := raw.(map[string]any)
		if !ok || upstreamJSONString(item, "type") != "function_call" {
			continue
		}
		id := upstreamResponsePublicID(item, nil)
		if id == "" {
			id = upstreamJSONString(item, "id")
		}
		call, ok := s.announceTool(s.bindTool(upstreamResponseToolKeys(nil, item)...), id, upstreamJSONString(item, "name"), upstreamJSONString(item, "arguments"), "done")
		if ok {
			calls = append(calls, call)
		}
	}
	if len(calls) == 0 {
		return nil
	}
	return []upstreamDelta{{tools: calls}}
}

func (s *upstreamDecodeState) observeAnthropicUsage(raw any) {
	usage, ok := raw.(map[string]any)
	if !ok {
		return
	}
	if value := upstreamJSONInt(usage["input_tokens"]); value > 0 {
		s.usage.prompt = value
	}
	if value := upstreamJSONInt(usage["output_tokens"]); value > 0 {
		s.usage.completion = value
	}
	if value := upstreamJSONInt(usage["cache_read_input_tokens"]); value > 0 {
		s.usage.cacheRead = value
	}
}

func (s *upstreamDecodeState) observeResponsesUsage(raw any) {
	response, ok := raw.(map[string]any)
	if !ok {
		return
	}
	usage, ok := response["usage"].(map[string]any)
	if !ok {
		return
	}
	if value := upstreamJSONInt(usage["input_tokens"]); value > 0 {
		s.usage.prompt = value
	}
	if value := upstreamJSONInt(usage["output_tokens"]); value > 0 {
		s.usage.completion = value
	}
	if details, ok := usage["input_tokens_details"].(map[string]any); ok {
		if value := upstreamJSONInt(details["cached_tokens"]); value > 0 {
			s.usage.cacheRead = value
		}
	}
}

func upstreamAnthropicStop(reason string) string {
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

func upstreamJSONString(obj map[string]any, key string) string {
	if obj == nil {
		return ""
	}
	value, _ := obj[key].(string)
	return value
}

func upstreamJSONInt(raw any) int {
	n, ok := upstreamJSONIntOK(raw)
	if !ok {
		return 0
	}
	return n
}

func upstreamJSONIntOK(raw any) (int, bool) {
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

func readUpstreamSSE(src io.Reader, handle func(eventType, data string) (bool, error)) error {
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
