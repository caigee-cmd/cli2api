package workbuddy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/core/stream"
)

// chatAggregate is the typed non-stream fold of a WorkBuddy SSE. Callers map
// it to ChatOutcome without Marshal→Unmarshal through an OpenAI-shaped map.
type chatAggregate struct {
	ID           string
	Model        string
	Created      int64
	Role         string
	Content      string
	Reasoning    string
	ToolCalls    json.RawMessage
	FinishReason string
	Usage        json.RawMessage
	HasID        bool
	HasCreated   bool
	HasUsage     bool
}

// Aggregate converts an upstream SSE stream into a typed completion fold,
// merging tool_calls by index and preserving reasoning_content.
func Aggregate(reader io.Reader) (chatAggregate, error) {
	toolCalls := map[int]map[string]any{}
	// Pass-through: do not invent finish_reason "stop" when upstream omitted it.
	finishReason := ""
	role := "assistant"
	var content, reasoning strings.Builder
	var order []int
	sawDone := false
	var agg chatAggregate

	scanner, release := stream.NewScanner(reader, 16*1024*1024)
	defer release()
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			sawDone = true
			break
		}
		var chunk struct {
			ID      string          `json:"id"`
			Model   string          `json:"model"`
			Created int64           `json:"created"`
			Usage   json.RawMessage `json:"usage"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Role             string          `json:"role"`
					Content          string          `json:"content"`
					ReasoningContent string          `json:"reasoning_content"`
					ToolCalls        json.RawMessage `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			continue
		}
		if chunk.ID != "" {
			agg.ID = chunk.ID
			agg.HasID = true
		}
		if chunk.Model != "" {
			agg.Model = chunk.Model
		}
		if chunk.Created != 0 {
			agg.Created = chunk.Created
			agg.HasCreated = true
		}
		if len(chunk.Usage) > 0 && string(chunk.Usage) != "null" {
			agg.Usage = chunk.Usage
			agg.HasUsage = true
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
		}
		if choice.Delta.Role != "" {
			role = choice.Delta.Role
		}
		content.WriteString(choice.Delta.Content)
		reasoning.WriteString(choice.Delta.ReasoningContent)
		if len(choice.Delta.ToolCalls) > 0 && string(choice.Delta.ToolCalls) != "null" {
			mergeToolCalls(toolCalls, &order, choice.Delta.ToolCalls)
		}
	}
	if err := scanner.Err(); err != nil {
		return chatAggregate{}, err
	}
	if !sawDone {
		return chatAggregate{}, fmt.Errorf("workbuddy stream ended before [DONE]")
	}

	agg.Role = role
	agg.Content = content.String()
	agg.Reasoning = reasoning.String()
	if len(toolCalls) > 0 {
		sort.Ints(order)
		calls := make([]any, 0, len(order))
		for _, index := range order {
			calls = append(calls, toolCalls[index])
		}
		if raw, err := json.Marshal(calls); err == nil {
			agg.ToolCalls = raw
		}
		if finishReason == "" || finishReason == "stop" {
			finishReason = "tool_calls"
		}
	}
	agg.FinishReason = finishReason
	return agg, nil
}

func mergeToolCalls(merged map[int]map[string]any, order *[]int, raw json.RawMessage) {
	var deltas []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &deltas); err != nil {
		return
	}
	for _, delta := range deltas {
		call, exists := merged[delta.Index]
		if !exists {
			call = map[string]any{"index": delta.Index}
			merged[delta.Index] = call
			*order = append(*order, delta.Index)
		}
		if delta.ID != "" {
			call["id"] = delta.ID
		}
		if delta.Type != "" {
			call["type"] = delta.Type
		}
		if delta.Function.Name != "" {
			function, _ := call["function"].(map[string]any)
			if function == nil {
				function = map[string]any{}
				call["function"] = function
			}
			function["name"] = delta.Function.Name
		}
		if delta.Function.Arguments != "" {
			function, _ := call["function"].(map[string]any)
			if function == nil {
				function = map[string]any{}
				call["function"] = function
			}
			arguments, _ := function["arguments"].(string)
			function["arguments"] = arguments + delta.Function.Arguments
		}
	}
}

// rewriteChatStream strips empty WorkBuddy delta fields. Upstream chat chunks
// always include content:"", reasoning_content:"", refusal:"", tool_calls:[],
// and a dummy function_call; OpenAI-compatible clients then render a flood of
// blank thinking events.
func rewriteChatStream(resp *http.Response) *http.Response {
	pr, pw := io.Pipe()
	go func() {
		defer resp.Body.Close()
		defer pw.Close()
		if err := copySanitizedSSE(resp.Body, pw); err != nil {
			_ = pw.CloseWithError(err)
		}
	}()
	out := *resp
	out.Body = pr
	out.ContentLength = -1
	header := resp.Header.Clone()
	header.Del("Content-Length")
	out.Header = header
	return &out
}

func copySanitizedSSE(src io.Reader, dst io.Writer) error {
	scanner, release := stream.NewScanner(src, 16*1024*1024)
	defer release()
	sentRole := false
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			if _, err := fmt.Fprintf(dst, "%s\n", line); err != nil {
				return err
			}
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		cleaned, ok := sanitizeSSEPayload(payload, &sentRole)
		if !ok {
			continue
		}
		if _, err := fmt.Fprintf(dst, "data: %s\n\n", cleaned); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// ssePayloadNeedsSanitize is the cheap gate before decoding a WorkBuddy SSE
// data payload. Clean content/reasoning deltas stay verbatim; frames with the
// empty/null junk WorkBuddy emits, usage (cache aliases), or a duplicate role
// still enter sanitize + remarsal.
func ssePayloadNeedsSanitize(payload string, stripRole bool) bool {
	if stripRole && strings.Contains(payload, `"role"`) {
		return true
	}
	if strings.Contains(payload, `"usage"`) {
		return true
	}
	markers := []string{
		`"content":""`, `"content": ""`,
		`"reasoning_content":""`, `"reasoning_content": ""`,
		`"refusal":""`, `"refusal": ""`,
		`"tool_calls":[]`, `"tool_calls": []`,
		`"tool_calls":null`, `"tool_calls": null`,
		`"function_call":null`, `"function_call": null`,
		`"function_call":{"name":""`, `"function_call": {"name": ""`,
		`"extra_fields":null`, `"extra_fields": null`,
		`"finish_reason":""`, `"finish_reason": ""`,
		`"finish_reason":null`, `"finish_reason": null`,
	}
	for _, marker := range markers {
		if strings.Contains(payload, marker) {
			return true
		}
	}
	return false
}

func sanitizeSSEPayload(payload string, sentRole *bool) (string, bool) {
	if payload == "[DONE]" {
		return payload, true
	}
	stripRole := sentRole != nil && *sentRole
	if !ssePayloadNeedsSanitize(payload, stripRole) {
		if sentRole != nil && !*sentRole && strings.Contains(payload, `"role"`) {
			*sentRole = true
		}
		return payload, true
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(payload)))
	decoder.UseNumber()
	var chunk map[string]any
	if err := decoder.Decode(&chunk); err != nil {
		return payload, true
	}
	keep := chunk["usage"] != nil
	if usageMap, ok := chunk["usage"].(map[string]any); ok {
		var cachedTokens any
		if ptd, ok := usageMap["prompt_tokens_details"].(map[string]any); ok {
			cachedTokens = ptd["cached_tokens"]
		}
		if cachedTokens == nil {
			cachedTokens = usageMap["cache_read_tokens"]
		}
		if cachedTokens == nil {
			cachedTokens = usageMap["prompt_cache_hit_tokens"]
		}
		if cachedTokens != nil {
			if _, ok := usageMap["cache_read_tokens"]; !ok {
				usageMap["cache_read_tokens"] = cachedTokens
			}
			if _, ok := usageMap["prompt_cache_hit_tokens"]; !ok {
				usageMap["prompt_cache_hit_tokens"] = cachedTokens
			}
			if _, ok := usageMap["prompt_tokens_details"]; !ok {
				usageMap["prompt_tokens_details"] = map[string]any{"cached_tokens": cachedTokens}
			}
		}
	}
	if choices, ok := chunk["choices"].([]any); ok {
		for _, raw := range choices {
			choice, _ := raw.(map[string]any)
			if choice == nil {
				continue
			}
			if delta, ok := choice["delta"].(map[string]any); ok {
				sanitizeDelta(delta)
				if sentRole != nil {
					if _, hasRole := delta["role"]; hasRole && *sentRole {
						delete(delta, "role")
					}
				}
				if len(delta) > 0 {
					keep = true
					if sentRole != nil {
						if _, hasRole := delta["role"]; hasRole {
							*sentRole = true
						}
					}
				}
			}
			switch finish := choice["finish_reason"].(type) {
			case string:
				if finish == "" {
					delete(choice, "finish_reason")
				} else {
					keep = true
				}
			case nil:
				delete(choice, "finish_reason")
			}
		}
	}
	if !keep {
		return "", false
	}
	encoded, err := json.Marshal(chunk)
	if err != nil {
		return payload, true
	}
	return string(encoded), true
}

func sanitizeDelta(delta map[string]any) {
	dropEmptyString(delta, "content")
	dropEmptyString(delta, "reasoning_content")
	dropEmptyString(delta, "refusal")
	if extra, ok := delta["extra_fields"]; ok && extra == nil {
		delete(delta, "extra_fields")
	}
	if calls, ok := delta["tool_calls"].([]any); ok && len(calls) == 0 {
		delete(delta, "tool_calls")
	}
	if delta["tool_calls"] == nil {
		delete(delta, "tool_calls")
	}
	switch call := delta["function_call"].(type) {
	case nil:
		delete(delta, "function_call")
	case map[string]any:
		name, _ := call["name"].(string)
		args, _ := call["arguments"].(string)
		if name == "" && args == "" {
			delete(delta, "function_call")
		}
	}
}

func dropEmptyString(delta map[string]any, key string) {
	value, ok := delta[key].(string)
	if ok && value == "" {
		delete(delta, key)
	}
}
