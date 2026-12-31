package custom

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

type sseAggregate struct {
	content   strings.Builder
	reasoning strings.Builder
	refusal   strings.Builder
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

type streamUsage struct {
	prompt     int
	completion int
	cacheRead  int
	present    bool
}

// chatContentDeltaPayload is the cheap gate before the full aggregate decode.
// Text deltas without tool_calls, usage, error, or a non-null
// finish_reason take a smaller typed struct (same idea as Zhipu / FreeMilk / Kimi).
func chatContentDeltaPayload(data string) bool {
	if strings.Contains(data, `"tool_calls"`) || strings.Contains(data, `"usage"`) || strings.Contains(data, `"error"`) {
		return false
	}
	return !strings.Contains(data, `"finish_reason":"`) && !strings.Contains(data, `"finish_reason": "`)
}

func chatPlainContentDelta(data string) (content, reasoning, refusal string, ok bool) {
	var chunk struct {
		Choices []struct {
			Delta struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Refusal          string `json:"refusal"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(data), &chunk) != nil {
		return "", "", "", false
	}
	for _, choice := range chunk.Choices {
		content += choice.Delta.Content
		reasoning += choice.Delta.ReasoningContent
		refusal += choice.Delta.Refusal
	}
	return content, reasoning, refusal, true
}

func collectChatSSE(body io.Reader, model string) (providers.ChatOutcome, error) {
	raw, err := io.ReadAll(io.LimitReader(body, 16<<20))
	if err != nil {
		return providers.ChatOutcome{}, err
	}
	// Pass-through: do not invent finish_reason "stop" when upstream omits it.
	agg := &sseAggregate{tools: map[int]*collectedTool{}}
	sawDone, sawFinish := false, false
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			sawDone = true
			continue
		}
		if chatContentDeltaPayload(data) {
			if deltaContent, deltaReasoning, deltaRefusal, ok := chatPlainContentDelta(data); ok {
				agg.content.WriteString(deltaContent)
				agg.reasoning.WriteString(deltaReasoning)
				agg.refusal.WriteString(deltaRefusal)
				continue
			}
		}
		var chunk struct {
			Error *struct {
				Message string `json:"message"`
				Code    any    `json:"code"`
			} `json:"error"`
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Refusal          string `json:"refusal"`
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
		if chunk.Error != nil {
			message := strings.TrimSpace(chunk.Error.Message)
			if message == "" {
				message = fmt.Sprintf("custom stream error (code %v)", chunk.Error.Code)
			}
			return providers.ChatOutcome{}, fmt.Errorf("custom stream: %s", message)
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
			agg.refusal.WriteString(choice.Delta.Refusal)
			if choice.FinishReason != "" {
				agg.finish = choice.FinishReason
				sawFinish = true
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
	if !sawDone && !sawFinish {
		return providers.ChatOutcome{}, fmt.Errorf("custom stream ended without a terminal frame")
	}
	outcome := providers.ChatOutcome{
		Model:        model,
		Content:      agg.content.String(),
		Reasoning:    agg.reasoning.String(),
		Refusal:      agg.refusal.String(),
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

// jsonCompletionToSSE rewrites a one-shot chat completion into chat deltas for
// endpoints that ignore stream=true.
func jsonCompletionToSSE(raw []byte, model string) ([]byte, error) {
	var completion struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Refusal          string `json:"refusal"`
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
	id := "chatcmpl-custom"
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
	if choice.Message.Refusal != "" {
		delta["refusal"] = choice.Message.Refusal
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
