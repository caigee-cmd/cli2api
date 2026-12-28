package codex

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

const maxSSELineSize = 4 << 20

// rewriteStream wraps the upstream Responses SSE body and emits an OpenAI
// chat-completions delta stream (`choices[].delta`) that the gateway relay
// consumes. Terminal event is data: [DONE].
func rewriteStream(body io.Reader, model string) (*streamResult, error) {
	pr, pw := io.Pipe()
	state := &streamConverter{model: model, writer: pw}
	go state.run(body)
	return &streamResult{Reader: pr}, nil
}

type streamResult struct {
	Reader io.Reader
}

// streamConverter translates codex Responses SSE events into chat-completions
// chunks line by line.
type streamConverter struct {
	model  string
	writer *io.PipeWriter

	// per-turn state
	textStarted      bool
	reasoningText    strings.Builder
	toolCalls        map[int]*pendingCall
	toolOrder        []int
	finishReason     string
	promptTokens     int
	completionTokens int
	sawTerminal      bool
}

type pendingCall struct {
	id        string
	name      string
	arguments strings.Builder
	announced bool
	index     int
}

func (c *streamConverter) run(body io.Reader) {
	defer c.writer.Close()
	scanCodexSSE(body, func(event, payload string) {
		c.handleEvent(event, payload)
	})
	if !c.sawTerminal {
		c.emitDone()
	}
}

// scanCodexSSE yields one logical event at a time. A data field split across
// several data: lines without a blank line is joined until the JSON object
// closes; otherwise the first fragment would be dropped and a split
// response.completed would lose usage.
func scanCodexSSE(body io.Reader, handle func(event, payload string)) {
	scanner, release := stream.NewScanner(body, maxSSELineSize)
	defer release()
	var eventName, data strings.Builder
	holding := false
	flush := func() {
		event := strings.TrimSpace(eventName.String())
		payload := strings.TrimSpace(data.String())
		eventName.Reset()
		data.Reset()
		holding = false
		if payload == "" {
			return
		}
		handle(event, payload)
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, "event:") {
			if holding && !jsonObjectOpen(data.String()) {
				flush()
			}
			if eventName.Len() > 0 {
				eventName.WriteString(" ")
			}
			eventName.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "event:")))
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		piece := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
		if holding && !jsonObjectOpen(data.String()) {
			flush()
		}
		if data.Len() > 0 {
			data.WriteByte('\n')
		}
		data.WriteString(piece)
		holding = true
		if !jsonObjectOpen(data.String()) {
			flush()
		}
	}
	flush()
}

// jsonObjectOpen reports a value that started an object or array and has not
// closed it. Strings and escapes are skipped so a brace inside text does not
// end the event early.
func jsonObjectOpen(payload string) bool {
	trimmed := strings.TrimSpace(payload)
	if trimmed == "" || trimmed == "[DONE]" || (trimmed[0] != '{' && trimmed[0] != '[') {
		return false
	}
	depth := 0
	inString := false
	escaped := false
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return false
			}
		}
	}
	return depth > 0
}

// responsesTextDeltaPayload / responsesReasoningDeltaPayload are cheap gates
// before a full map unmarshal. Text and reasoning deltas are the bulk of a
// chat stream; they only need the plain "delta" string.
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

func (c *streamConverter) handleEvent(event, payload string) {
	if responsesTextDeltaPayload(payload) {
		if d, ok := responsesPlainDelta(payload); ok {
			c.emitContent(d)
		}
		return
	}
	if responsesReasoningDeltaPayload(payload) {
		if d, ok := responsesPlainDelta(payload); ok {
			c.emitReasoning(d)
		}
		return
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(payload), &obj) != nil {
		return
	}
	typ := event
	if t := rawMapString(obj, "type"); t != "" {
		typ = t
	}
	switch typ {
	case "response.output_text.delta":
		var d string
		if json.Unmarshal(obj["delta"], &d) == nil {
			c.emitContent(d)
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		var d string
		if json.Unmarshal(obj["delta"], &d) == nil {
			c.emitReasoning(d)
		}
	case "response.output_item.added", "response.output_item.done":
		// The tool name rides on the item; the argument events that follow
		// carry only the item id. Record it here so the announced tool_call is
		// never sent with an empty name: a client cannot dispatch a call whose
		// name is empty, and replaying that empty name in history makes the
		// upstream reject the whole request.
		var item struct {
			Type   string `json:"type"`
			ID     string `json:"id"`
			CallID string `json:"call_id"`
			Name   string `json:"name"`
		}
		if json.Unmarshal(obj["item"], &item) != nil {
			return
		}
		if item.Type != "function_call" && item.Type != "custom_tool_call" {
			return
		}
		var outputIndex int
		_ = json.Unmarshal(obj["output_index"], &outputIndex)
		call := c.toolCall(outputIndex, item.ID)
		if item.Name != "" && call.name == "" {
			call.name = item.Name
		}
		if item.CallID != "" {
			call.id = item.CallID
		}
	case "response.function_call_arguments.delta":
		var delta struct {
			Delta       string `json:"delta"`
			ItemID      string `json:"item_id"`
			OutputIndex int    `json:"output_index"`
		}
		if json.Unmarshal([]byte(payload), &delta) == nil {
			c.emitToolArgDelta(delta.OutputIndex, delta.ItemID, delta.Delta)
		}
	case "response.function_call_arguments.done", "response.custom_tool_call_input.done":
		var done struct {
			OutputIndex int    `json:"output_index"`
			ItemID      string `json:"item_id"`
			Name        string `json:"name"`
			CallID      string `json:"call_id"`
			Arguments   string `json:"arguments"`
			Input       string `json:"input"`
		}
		if json.Unmarshal([]byte(payload), &done) == nil {
			c.emitToolDone(done.OutputIndex, done.ItemID, done.CallID, done.Name, firstNonEmpty(done.Arguments, done.Input))
		}
	case "response.completed", "response.incomplete":
		var resp struct {
			Response struct {
				Status string `json:"status"`
				Usage  struct {
					InputTokens  int `json:"input_tokens"`
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
				Output []json.RawMessage `json:"output"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(payload), &resp) == nil {
			c.promptTokens = resp.Response.Usage.InputTokens
			c.completionTokens = resp.Response.Usage.OutputTokens
			// Pass-through: do not invent finish_reason "stop" when Responses omits it.
			// incomplete→"length" is the intentional Responses↔Chat Completions
			// semantic map (gateway maps "length" back to response.incomplete).
			if typ == "response.incomplete" {
				c.finishReason = "length"
			}
			if len(c.toolOrder) > 0 {
				c.finishReason = "tool_calls"
			}
			c.sawTerminal = true
			c.emitUsage()
			c.emitFinish()
		}
	case "response.failed", "error":
		var errObj struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		}
		_ = json.Unmarshal([]byte(payload), &errObj)
		c.emitDone()
		c.sawTerminal = true
	case "response.created":
		// no-op; gateway synthesizes its own response.created
	}
}

func (c *streamConverter) emitContent(text string) {
	if text == "" {
		return
	}
	c.textStarted = true
	c.writeChunk(openAIStreamChunk{
		Choices: []openAIStreamChoice{{Index: 0, Delta: openAIStreamDelta{Content: text}}},
	})
}

func (c *streamConverter) emitReasoning(text string) {
	if text == "" {
		return
	}
	c.reasoningText.WriteString(text)
	c.writeChunk(openAIStreamChunk{
		Choices: []openAIStreamChoice{{Index: 0, Delta: openAIStreamDelta{ReasoningContent: text}}},
	})
}

func (c *streamConverter) toolCall(outputIndex int, itemID string) *pendingCall {
	if c.toolCalls == nil {
		c.toolCalls = map[int]*pendingCall{}
	}
	call, ok := c.toolCalls[outputIndex]
	if !ok {
		call = &pendingCall{index: len(c.toolOrder)}
		c.toolCalls[outputIndex] = call
		c.toolOrder = append(c.toolOrder, outputIndex)
	}
	if itemID != "" && call.id == "" {
		call.id = itemID
	}
	return call
}

func (c *streamConverter) emitToolArgDelta(outputIndex int, itemID, delta string) {
	call := c.toolCall(outputIndex, itemID)
	call.arguments.WriteString(delta)
	if !call.announced {
		return
	}
	c.writeChunk(openAIStreamChunk{
		Choices: []openAIStreamChoice{{
			Index: 0,
			Delta: openAIStreamDelta{ToolCalls: []openAIToolCall{{
				Index:    call.index,
				Function: openAIToolFunction{Arguments: delta},
			}}},
		}},
	})
}

func (c *streamConverter) emitToolDone(outputIndex int, itemID, callID, name, arguments string) {
	call := c.toolCall(outputIndex, itemID)
	if callID != "" {
		call.id = callID
	}
	if name != "" {
		call.name = name
	}
	if arguments != "" && call.arguments.Len() == 0 {
		call.arguments.WriteString(arguments)
	}
	if call.announced {
		return
	}
	call.announced = true
	c.writeChunk(openAIStreamChunk{
		Choices: []openAIStreamChoice{{
			Index: 0,
			Delta: openAIStreamDelta{ToolCalls: []openAIToolCall{{
				Index: call.index,
				ID:    firstNonEmpty(call.id, fmt.Sprintf("call_%d", call.index)),
				Type:  "function",
				Function: openAIToolFunction{
					Name:      call.name,
					Arguments: call.arguments.String(),
				},
			}}},
		}},
	})
}

func (c *streamConverter) emitUsage() {
	if c.promptTokens == 0 && c.completionTokens == 0 {
		return
	}
	c.writeChunk(openAIStreamChunk{
		Usage: &openAIStreamUsage{
			PromptTokens:     c.promptTokens,
			CompletionTokens: c.completionTokens,
			TotalTokens:      c.promptTokens + c.completionTokens,
		},
	})
}

func (c *streamConverter) emitFinish() {
	finish := c.finishReason
	if len(c.toolOrder) > 0 && finish != "length" {
		finish = "tool_calls"
	}
	c.writeChunk(openAIStreamChunk{
		Choices: []openAIStreamChoice{{Index: 0, Delta: openAIStreamDelta{}, FinishReason: finish}},
	})
	c.emitDone()
}

func (c *streamConverter) emitDone() {
	_, _ = c.writer.Write([]byte("data: [DONE]\n\n"))
}

// Typed OpenAI chat-completion.chunk wire for Codex Responses→Chat SSE emit.
type openAIStreamChunk struct {
	ID      string               `json:"id"`
	Object  string               `json:"object"`
	Created int64                `json:"created"`
	Model   string               `json:"model"`
	Choices []openAIStreamChoice `json:"choices,omitempty"`
	Usage   *openAIStreamUsage   `json:"usage,omitempty"`
}

type openAIStreamChoice struct {
	Index        int               `json:"index"`
	Delta        openAIStreamDelta `json:"delta"`
	FinishReason string            `json:"finish_reason,omitempty"`
}

type openAIStreamDelta struct {
	Content          string           `json:"content,omitempty"`
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	ToolCalls        []openAIToolCall `json:"tool_calls,omitempty"`
}

type openAIToolCall struct {
	Index    int                `json:"index"`
	ID       string             `json:"id,omitempty"`
	Type     string             `json:"type,omitempty"`
	Function openAIToolFunction `json:"function"`
}

type openAIToolFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type openAIStreamUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func (c *streamConverter) writeChunk(chunk openAIStreamChunk) {
	chunk.Object = "chat.completion.chunk"
	chunk.Model = c.model
	chunk.Created = time.Now().Unix()
	chunk.ID = "chatcmpl-codex"
	payload, err := json.Marshal(chunk)
	if err != nil {
		return
	}
	_, _ = c.writer.Write([]byte("data: " + string(payload) + "\n\n"))
}

// aggregate reads a full upstream Responses SSE body and returns the final
// ChatOutcome, used for non-stream requests.
func aggregate(body io.Reader, model string) (providers.ChatOutcome, error) {
	// Pass-through: do not invent finish_reason "stop" when Responses omits it.
	outcome := providers.ChatOutcome{Model: model}
	var content strings.Builder
	var reasoning strings.Builder
	var toolCalls []json.RawMessage
	sawTerminal := false

	scanCodexSSE(body, func(_, payload string) {
		if responsesTextDeltaPayload(payload) {
			if d, ok := responsesPlainDelta(payload); ok {
				content.WriteString(d)
			}
			return
		}
		if responsesReasoningDeltaPayload(payload) {
			if d, ok := responsesPlainDelta(payload); ok {
				reasoning.WriteString(d)
			}
			return
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(payload), &obj) != nil {
			return
		}
		switch rawMapString(obj, "type") {
		case "response.output_text.delta":
			var d string
			if json.Unmarshal(obj["delta"], &d) == nil {
				content.WriteString(d)
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			var d string
			if json.Unmarshal(obj["delta"], &d) == nil {
				reasoning.WriteString(d)
			}
		case "response.completed", "response.incomplete":
			var resp struct {
				Response struct {
					Status string `json:"status"`
					Usage  *struct {
						InputTokens  int `json:"input_tokens"`
						OutputTokens int `json:"output_tokens"`
					} `json:"usage"`
					Output []json.RawMessage `json:"output"`
				} `json:"response"`
			}
			if json.Unmarshal([]byte(payload), &resp) == nil {
				if resp.Response.Usage != nil {
					// Pass-through: only label usage.source when upstream sent usage.
					outcome.UsageSource = "upstream"
					outcome.PromptTokens = resp.Response.Usage.InputTokens
					outcome.CompletionTokens = resp.Response.Usage.OutputTokens
				}
				if rawMapString(obj, "type") == "response.incomplete" {
					// Intentional semantic map: Responses incomplete ↔ Chat "length".
					outcome.FinishReason = "length"
				}
				// Extract tool calls from completed output items.
				for _, item := range resp.Response.Output {
					var parsed struct {
						Type      string `json:"type"`
						CallID    string `json:"call_id"`
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					}
					if json.Unmarshal(item, &parsed) != nil || parsed.Type != "function_call" {
						continue
					}
					encoded, _ := json.Marshal(map[string]any{
						"id":   parsed.CallID,
						"type": "function",
						"function": map[string]any{
							"name":      parsed.Name,
							"arguments": parsed.Arguments,
						},
					})
					toolCalls = append(toolCalls, encoded)
				}
				sawTerminal = true
			}
		}
	})
	if !sawTerminal {
		return outcome, fmt.Errorf("codex stream ended without terminal event")
	}
	outcome.Content = content.String()
	outcome.Reasoning = reasoning.String()
	if len(toolCalls) > 0 {
		outcome.ToolCalls = json.RawMessage("[" + strings.Join(rawMessages(toolCalls), ",") + "]")
		outcome.FinishReason = "tool_calls"
	}
	return outcome, nil
}

func rawMessages(items []json.RawMessage) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, string(item))
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// responseBody returns a synthetic *http.Response wrapping the rewritten stream.
type responseBody struct {
	io.Reader
	closer io.Closer
}

func (r *responseBody) Close() error {
	var first error
	if closer, ok := r.Reader.(io.Closer); ok {
		first = closer.Close()
	}
	if err := r.closer.Close(); first == nil {
		first = err
	}
	return first
}
