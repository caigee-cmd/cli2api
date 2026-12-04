package workbuddy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Aggregate converts an upstream SSE stream into one Chat Completions object,
// merging tool_calls by index and preserving reasoning_content.
func Aggregate(reader io.Reader) (map[string]any, error) {
	result := map[string]any{
		"object": "chat.completion",
	}
	message := map[string]any{"role": "assistant"}
	toolCalls := map[string]map[string]any{}
	indexToKey := map[int]string{}
	finishReason := "stop"
	var content, reasoning strings.Builder
	var order []string
	sawDone := false
	var terminalErr error

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var frame []string
	flush := func() error {
		if len(frame) == 0 {
			return nil
		}
		payload := sseDataPayload(frame)
		frame = nil
		if payload == "" {
			return nil
		}
		if payload == "[DONE]" {
			sawDone = true
			return errSSEStreamDone
		}
		// A terminal error frame is authoritative: never aggregate the content
		// that happened to arrive before it into a successful completion, and
		// never let a later [DONE] turn the failure into success.
		if terminal, ok := terminalSSEPayloadError(payload); ok {
			terminalErr = terminal
			return errSSEStreamDone
		}
		var chunk struct {
			ID      string `json:"id"`
			Model   string `json:"model"`
			Created int64  `json:"created"`
			Usage   any    `json:"usage"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Role             string          `json:"role"`
					Content          string          `json:"content"`
					ReasoningContent string          `json:"reasoning_content"`
					ToolCalls        json.RawMessage `json:"tool_calls"`
				} `json:"delta"`
				Message json.RawMessage `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return nil
		}
		if chunk.ID != "" {
			result["id"] = chunk.ID
		}
		if chunk.Model != "" {
			result["model"] = chunk.Model
		}
		if chunk.Created != 0 {
			result["created"] = chunk.Created
		}
		if chunk.Usage != nil {
			result["usage"] = chunk.Usage
		}
		if len(chunk.Choices) == 0 {
			return nil
		}
		choice := chunk.Choices[0]
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
		}
		if choice.Delta.Role != "" {
			message["role"] = choice.Delta.Role
		}
		content.WriteString(choice.Delta.Content)
		reasoning.WriteString(choice.Delta.ReasoningContent)
		if len(choice.Delta.ToolCalls) > 0 && string(choice.Delta.ToolCalls) != "null" {
			mergeToolCalls(toolCalls, indexToKey, &order, choice.Delta.ToolCalls)
		}
		return nil
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				if errors.Is(err, errSSEStreamDone) {
					break
				}
				return nil, err
			}
			continue
		}
		frame = append(frame, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if terminalErr != nil {
		return nil, terminalErr
	}
	if !sawDone {
		return nil, fmt.Errorf("workbuddy stream ended before [DONE]")
	}

	message["content"] = content.String()
	if reasoning.Len() > 0 {
		message["reasoning_content"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		calls := make([]any, 0, len(order))
		for _, key := range order {
			calls = append(calls, toolCalls[key])
		}
		message["tool_calls"] = calls
	}
	if result["id"] == nil {
		result["id"] = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	}
	if result["created"] == nil {
		result["created"] = time.Now().Unix()
	}
	result["choices"] = []map[string]any{{
		"index":         0,
		"message":       message,
		"finish_reason": finishReason,
	}}
	return result, nil
}

func mergeToolCalls(merged map[string]map[string]any, indexToKey map[int]string, order *[]string, raw json.RawMessage) {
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
		key := ""
		if delta.ID != "" {
			key = "id:" + delta.ID
		} else if previous, ok := indexToKey[delta.Index]; ok {
			key = previous
		} else {
			key = fmt.Sprintf("index:%d", delta.Index)
		}
		if delta.ID != "" {
			if previous, ok := indexToKey[delta.Index]; ok && previous != key {
				if call, exists := merged[previous]; exists && call["id"] == nil {
					call["id"] = delta.ID
					merged[key] = call
					delete(merged, previous)
					for i, orderedKey := range *order {
						if orderedKey == previous {
							(*order)[i] = key
							break
						}
					}
				}
			}
			indexToKey[delta.Index] = key
		} else {
			indexToKey[delta.Index] = key
		}
		call, exists := merged[key]
		if !exists {
			call = map[string]any{"index": delta.Index}
			merged[key] = call
			*order = append(*order, key)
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
			if name, _ := function["name"].(string); name == "" {
				function["name"] = delta.Function.Name
			}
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
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	sentRole := false
	var frame []string
	flush := func() error {
		if len(frame) == 0 {
			return nil
		}
		payload := sseDataPayload(frame)
		original := strings.Join(frame, "\n") + "\n\n"
		frame = nil
		if payload == "" {
			return nil
		}
		if payload == "[DONE]" {
			if _, err := io.WriteString(dst, original); err != nil {
				return err
			}
			return errSSEStreamDone
		}
		// Preserve the upstream failure frame verbatim: the sanitizer used to
		// drop a frame that carried only an error object, leaving the later
		// [DONE] as the only terminal signal and turning a failure into success.
		if terminal, ok := terminalSSEPayloadError(payload); ok {
			if _, err := io.WriteString(dst, original); err != nil {
				return err
			}
			return terminal
		}
		cleaned, ok := sanitizeSSEPayload(payload, &sentRole)
		if !ok {
			return nil
		}
		if _, err := fmt.Fprintf(dst, "data: %s\n\n", cleaned); err != nil {
			return err
		}
		return nil
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				if errors.Is(err, errSSEStreamDone) {
					return nil
				}
				return err
			}
			continue
		}
		frame = append(frame, line)
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := flush(); err != nil && !errors.Is(err, errSSEStreamDone) {
		return err
	}
	return nil
}

var errSSEStreamDone = errors.New("sse stream reached its terminal frame")

// sseDataPayload joins every data: line in an SSE frame. The SSE specification
// concatenates multiple data lines with a newline before JSON decoding; treating
// each line as a separate payload made a legal multi-line error look like two
// unparseable chunks and let the following [DONE] become the only terminal frame.
func sseDataPayload(frame []string) string {
	parts := make([]string, 0, len(frame))
	for _, line := range frame {
		line = strings.TrimSuffix(line, "\r")
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		value := strings.TrimPrefix(line, "data:")
		if strings.HasPrefix(value, " ") {
			value = value[1:]
		}
		parts = append(parts, value)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// terminalSSEPayloadError reports whether a data payload is an upstream
// terminal failure rather than a chat chunk. WorkBuddy emits several error
// envelopes (OpenAI-shaped {"error":{...}}, {"type":"error",...}, and
// {"code":...,"msg":...}); all of them must stop the relay instead of being
// filtered out and replaced by the following [DONE].
func terminalSSEPayloadError(payload string) (*providers.Error, bool) {
	if payload == "" || payload == "[DONE]" {
		return nil, false
	}
	var chunk map[string]any
	if json.Unmarshal([]byte(payload), &chunk) != nil {
		return nil, false
	}
	rawErr, hasError := chunk["error"]
	hasError = hasError && rawErr != nil
	typ, _ := chunk["type"].(string)
	isErrorType := strings.EqualFold(strings.TrimSpace(typ), "error") || strings.EqualFold(strings.TrimSpace(typ), "response.failed")
	_, hasChoices := chunk["choices"]
	code := stringifySSECode(chunk["code"])
	message := firstSSEString(chunk, "message", "msg")
	if !hasError && !isErrorType {
		// A bare code/message object without choices is still an upstream
		// failure; a normal chunk always carries choices or usage.
		if hasChoices || chunk["usage"] != nil || code == "" || message == "" {
			return nil, false
		}
	}
	status := 0
	for _, key := range []string{"status", "status_code", "statusCode"} {
		if value, ok := chunk[key].(float64); ok && value >= 400 && value <= 599 {
			status = int(value)
			break
		}
	}
	if status == 0 {
		if value, ok := chunk["code"].(float64); ok && value >= 400 && value <= 599 {
			status = int(value)
		}
	}
	inner, _ := rawErr.(map[string]any)
	if inner != nil {
		if message == "" {
			message = firstSSEString(inner, "message", "msg")
		}
		if code == "" {
			code = stringifySSECode(inner["code"])
		}
		if typ == "" {
			typ, _ = inner["type"].(string)
			typ = strings.TrimSpace(typ)
		}
		if status == 0 {
			if value, ok := inner["status"].(float64); ok && value >= 400 && value <= 599 {
				status = int(value)
			}
		}
	}
	if message == "" {
		message = strings.TrimSpace(payload)
	}
	if typ == "" {
		typ = "error"
	}
	return &providers.Error{Status: status, Message: message, Code: code, Type: typ}, true
}

func stringifySSECode(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case float64:
		if typed == float64(int64(typed)) {
			return fmt.Sprintf("%d", int64(typed))
		}
		return fmt.Sprintf("%v", typed)
	default:
		return ""
	}
}

func firstSSEString(obj map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := obj[key].(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func sanitizeSSEPayload(payload string, sentRole *bool) (string, bool) {
	if payload == "[DONE]" {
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
