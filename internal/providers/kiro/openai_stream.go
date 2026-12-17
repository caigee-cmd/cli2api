package kiro

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// writeOpenAIStream reads a CreateResponse SSE body once and writes OpenAI
// chat-completion chunks. A tool call is announced only after the upstream
// emits a complete call (name plus valid argument JSON), because the Anthropic
// relay opens a tool_use block on the first chunk that carries a name and then
// treats every later arguments fragment as input_json_delta. Sending the name
// before the JSON is finished would leave the client with a partial object.
func writeOpenAIStream(body io.ReadCloser, model string, names map[string]string, filter *markupFilter, cache *cacheTurn) *http.Response {
	pr, pw := io.Pipe()
	go func() {
		defer body.Close()
		defer pw.Close()
		writeConsumed(pw, model, responsesSSESource(body), names, filter, cache)
	}()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(pr),
	}
}

// writeConsumed turns one event source into OpenAI chat chunks. Tool calls are
// announced only after the upstream emits a complete call. names maps a Kiro
// tool name back to the name the client declared. cache, when set, adds the
// local prompt-cache estimate and is stored only after a clean stream.
func writeConsumed(w io.Writer, model string, source eventSource, names map[string]string, filter *markupFilter, cache *cacheTurn) {
	index := 0
	var inputTokens, outputTokens int
	var credits, contextPct float64
	sawCredits := false
	var produced tokenCounter
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	finish := ""
	err := consumeEvents(source, &streamCallbacks{
		OnText: func(text string, thinking bool) {
			produced.add(text)
			delta := openAIStreamDelta{}
			if thinking {
				delta.ReasoningContent = text
			} else {
				text = filter.push(text)
				if text == "" {
					return
				}
				delta.Content = text
			}
			if delta.Content == "" && delta.ReasoningContent == "" {
				return
			}
			writeChunk(w, model, delta, nil, "")
		},
		OnToolUse: func(tool toolUse) {
			finish = "tool_calls"
			filter.seen(tool)
			if client := names[tool.Name]; client != "" {
				tool.Name = client
			}
			arguments, _ := json.Marshal(tool.Input)
			produced.add(tool.Name)
			produced.add(string(arguments))
			writeChunk(w, model, openAIStreamDelta{}, []openAIToolCall{toolChunk(index, tool.ID, tool.Name, string(arguments))}, "")
			index++
		},
		OnComplete: func(input, output int) { inputTokens, outputTokens = input, output },
		OnCredits: func(value float64) {
			credits, sawCredits = value, true
		},
		OnContextUsage: func(pct float64) { contextPct = pct },
	})
	if tail := filter.flush(); tail != "" && err == nil {
		writeChunk(w, model, openAIStreamDelta{Content: tail}, nil, "")
	}
	for _, tool := range filter.rescued(err == nil) {
		finish = "tool_calls"
		if client := names[tool.Name]; client != "" {
			tool.Name = client
		}
		if tool.ID == "" {
			tool.ID = newToolID()
		}
		arguments, _ := json.Marshal(tool.Input)
		writeChunk(w, model, openAIStreamDelta{}, []openAIToolCall{toolChunk(index, tool.ID, tool.Name, string(arguments))}, "")
		index++
	}
	if err != nil {
		payload, _ := json.Marshal(struct {
			Error struct {
				Message string `json:"message"`
				Type    string `json:"type"`
			} `json:"error"`
		}{Error: struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		}{Message: err.Error(), Type: "upstream_error"}})
		fmt.Fprintf(w, "data: %s\n\n", payload)
	}
	usage := streamUsage(model, inputTokens, outputTokens, contextPct, produced.total(), credits, sawCredits, cache.estimate())
	if err == nil {
		cache.commit()
	}
	done := openAIStreamChunk{
		ID:      "chatcmpl-kiro",
		Object:  "chat.completion.chunk",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []openAIStreamChoice{{Index: 0, Delta: openAIStreamDelta{}, FinishReason: finish}},
	}
	if len(usage) > 0 {
		done.Usage = usage
	}
	encoded, _ := json.Marshal(done)
	fmt.Fprintf(w, "data: %s\n\n", encoded)
	io.WriteString(w, "data: [DONE]\n\n")
}

type openAIStreamChunk struct {
	ID      string               `json:"id"`
	Object  string               `json:"object"`
	Created int64                `json:"created"`
	Model   string               `json:"model"`
	Choices []openAIStreamChoice `json:"choices"`
	Usage   any                  `json:"usage,omitempty"`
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
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIToolFunction `json:"function"`
}

type openAIToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func writeChunk(w io.Writer, model string, delta openAIStreamDelta, tools []openAIToolCall, finish string) {
	if len(tools) > 0 {
		delta.ToolCalls = tools
	}
	chunk := openAIStreamChunk{
		ID:      "chatcmpl-kiro",
		Object:  "chat.completion.chunk",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []openAIStreamChoice{{Index: 0, Delta: delta, FinishReason: finish}},
	}
	encoded, err := json.Marshal(chunk)
	if err != nil {
		return
	}
	fmt.Fprintf(w, "data: %s\n\n", encoded)
}

func toolChunk(index int, id, name, arguments string) openAIToolCall {
	return openAIToolCall{
		Index: index,
		ID:    id,
		Type:  "function",
		Function: openAIToolFunction{
			Name:      name,
			Arguments: arguments,
		},
	}
}
