package deveco

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
)

// DevEco reports context overflow in its own dialect: streaming turns end
// with HTTP 200 + an SSE error whose `type` is `OverLimitRequestBody` and
// whose `code` is "400"; non-streaming turns use an HTTP 400 body of the same
// shape. OpenAI-compatible clients only look for `context_length_exceeded`
// (or a handful of English phrases), so without this rewrite the turn
// surfaces as an ordinary error and automatic compaction never runs.

var overflowTextPatterns = []string{
	"当前对话达到上下文容量上限",
	"this conversation has reached its limit",
	"maximum context length is",
	"prompt is too long",
	"input is too long for requested model",
	"exceeds the context window",
	"context length exceeded",
	"context_length_exceeded",
	"request entity too large",
}

// overflowPayloadMaybe is the cheap gate before a full map unmarshal. Ordinary
// chat deltas never mention these markers; only overflow / context-limit
// frames need the rewrite path.
func overflowPayloadMaybe(text string) bool {
	if strings.Contains(text, "OverLimitRequestBody") {
		return true
	}
	lower := strings.ToLower(text)
	for _, pattern := range overflowTextPatterns {
		if strings.Contains(lower, strings.ToLower(pattern)) {
			return true
		}
	}
	return false
}

func isContextOverflowPayload(payload map[string]any) bool {
	node := payload
	if nested, ok := payload["error"].(map[string]any); ok && nested != nil {
		node = nested
	}
	if typ, _ := node["type"].(string); typ == "OverLimitRequestBody" {
		return true
	}
	text := stringFieldOf(node, "message") + "\n" + stringFieldOf(payload, "message")
	if param, ok := node["param"].(map[string]any); ok {
		text += "\n" + stringFieldOf(param, "originalMessage")
	}
	lower := strings.ToLower(text)
	for _, pattern := range overflowTextPatterns {
		if strings.Contains(lower, strings.ToLower(pattern)) {
			return true
		}
	}
	return false
}

func stringFieldOf(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

// overflowMessage keeps the gateway's prose and appends a phrase clients know.
func overflowMessage(payload map[string]any) string {
	node := payload
	if nested, ok := payload["error"].(map[string]any); ok && nested != nil {
		node = nested
	}
	text := strings.TrimSpace(stringFieldOf(node, "message"))
	lower := strings.ToLower(text)
	for _, phrase := range []string{"maximum context length is", "prompt is too long", "exceeds the context window", "context_length_exceeded", "request entity too large"} {
		if strings.Contains(lower, phrase) {
			return text
		}
	}
	if text == "" {
		return "Input exceeds the context window of this model."
	}
	return text + "\n\nInput exceeds the context window of this model."
}

// normalizeContextOverflowPayload rewrites a context-overflow payload into the
// standard error shape; nil when the payload is not an overflow.
func normalizeContextOverflowPayload(payload map[string]any) map[string]any {
	if !isContextOverflowPayload(payload) {
		return nil
	}
	if nested, ok := payload["error"].(map[string]any); ok && nested != nil {
		out := make(map[string]any, len(payload))
		for k, v := range payload {
			out[k] = v
		}
		merged := make(map[string]any, len(nested))
		for k, v := range nested {
			merged[k] = v
		}
		merged["type"] = "invalid_request_error"
		merged["code"] = "context_length_exceeded"
		merged["message"] = overflowMessage(payload)
		out["error"] = merged
		return out
	}
	return map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    "invalid_request_error",
			"code":    "context_length_exceeded",
			"message": overflowMessage(payload),
		},
	}
}

// wrapOverflowSSE rewrites overflow-shaped SSE frames to OpenAI-compatible
// context_length_exceeded errors while the stream is relayed (HTTP 200 path).
func wrapOverflowSSE(body io.ReadCloser) io.ReadCloser {
	if body == nil {
		return nil
	}
	pr, pw := io.Pipe()
	go func() {
		defer body.Close()
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		var writeErr error
		for scanner.Scan() {
			line := rewriteContextOverflowSseLine(scanner.Text())
			if _, writeErr = io.WriteString(pw, line+"\n"); writeErr != nil {
				break
			}
		}
		if writeErr != nil {
			_ = pw.CloseWithError(writeErr)
			return
		}
		if err := scanner.Err(); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.Close()
	}()
	return pr
}

// rewriteContextOverflowSseLine rewrites one SSE `data:` line carrying a
// DevEco overflow error.
func rewriteContextOverflowSseLine(line string) string {
	carriage := ""
	if strings.HasSuffix(line, "\r") {
		carriage = "\r"
		line = strings.TrimSuffix(line, "\r")
	}
	const prefix = "data:"
	if !strings.HasPrefix(strings.TrimSpace(line), prefix) {
		return line + carriage
	}
	idx := strings.Index(line, prefix)
	payloadText := strings.TrimSpace(line[idx+len(prefix):])
	if payloadText == "" || payloadText == "[DONE]" {
		return line + carriage
	}
	if !overflowPayloadMaybe(payloadText) {
		return line + carriage
	}
	var payload map[string]any
	if json.Unmarshal([]byte(payloadText), &payload) != nil {
		return line + carriage
	}
	normalized := normalizeContextOverflowPayload(payload)
	if normalized == nil {
		return line + carriage
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return line + carriage
	}
	return line[:idx] + prefix + " " + string(encoded) + carriage
}

// rewriteContextOverflowBody rewrites a whole non-stream JSON overflow body;
// empty string when it is not an overflow.
func rewriteContextOverflowBody(text string) string {
	trimmed := strings.TrimSpace(text)
	if !overflowPayloadMaybe(trimmed) {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(trimmed), &payload) != nil {
		return ""
	}
	normalized := normalizeContextOverflowPayload(payload)
	if normalized == nil {
		return ""
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// contextOverflowMessageFromBody returns the overflow message for a raw body,
// or "" when it is not a context overflow.
func contextOverflowMessageFromBody(text string) string {
	trimmed := strings.TrimSpace(text)
	if !overflowPayloadMaybe(trimmed) {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal([]byte(trimmed), &payload) != nil {
		return ""
	}
	if !isContextOverflowPayload(payload) {
		return ""
	}
	return overflowMessage(payload)
}
