package gateway

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// RelayNativeResponsesStream relays an upstream OpenAI Responses SSE body
// while observing the frames needed for accounting: first-token timing,
// terminal status, and token usage. It writes no events of its own except one:
// when the terminal response carries a tool call that violates the request
// contract, the success terminal is replaced with a structured error.
//
// Frames are relayed verbatim except for one rewrite: when names is non-empty,
// flattened namespace tool names (the form providers receive) are restored to
// the caller's namespace + name on function_call items, exactly as the
// compatibility relay does. Frames that carry no such tool call stay
// byte-for-byte.
func RelayNativeResponsesStream(writer io.Writer, body io.Reader, names map[string]translate.ResponseToolName, requests ...toolcall.Request) (StreamRelayStats, error) {
	body, stopFirstFrame := guardFirstFrame(body)
	defer stopFirstFrame()
	var stats StreamRelayStats
	var canonical toolcall.Request
	if len(requests) > 0 {
		canonical = requests[0]
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineSize)
	var frame []string
	flush := func() error {
		if len(frame) == 0 {
			return nil
		}
		eventName, data := parseSSEFrame(frame)
		classifiedErr := classifyStreamSSEError(eventName, data)
		event, eventOK := translate.ParseResponsesEvent(data)
		if classifiedErr == nil && eventOK && event.Terminal && event.FinishReason != "error" {
			if validateErr := validateNativeResponsesToolOutput(event.Response, canonical); validateErr != nil {
				stats.UpstreamTerminal = "done"
				stats.DownstreamTerminal, stats.FlushState = "error", "ok"
				stats.FinishReason = "error"
				frame = nil
				if writeErr := writeResponsesStreamError(writer, validateErr); writeErr != nil {
					stats.DownstreamTerminal, stats.FlushState = "error", "error"
					return writeErr
				}
				return validateErr
			}
		}
		output := restoreNativeFrameToolNames(frame, data, names)
		if classifiedErr != nil {
			// Native Responses frames are otherwise relayed verbatim, but an
			// upstream failure frame is an error exit: its message must never
			// carry an upstream body or credential to the client.
			output = sanitizeNativeFailureFrame(eventName, data, executor.ClassifyError(classifiedErr))
		}
		if _, err := io.WriteString(writer, output); err != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			frame = nil
			return &StreamRelayWriteError{err: err}
		}
		frame = nil
		if classifiedErr != nil {
			// This error frame is already on the wire. Mark it terminal so the
			// handler does not synthesize another failure frame.
			stats.FinishReason = "error"
			stats.UpstreamTerminal = "error"
			stats.DownstreamTerminal, stats.FlushState = "error", "ok"
			return classifiedErr
		}
		payload := strings.TrimSpace(data)
		if payload == "" || payload == "[DONE]" {
			return nil
		}
		event, ok := translate.ParseResponsesEvent(payload)
		if !ok {
			return nil
		}
		if stats.FirstTokenAt == nil && event.FirstToken {
			now := time.Now()
			stats.FirstTokenAt = &now
		}
		if !event.Terminal {
			return nil
		}
		stats.FinishReason = event.FinishReason
		stats.PromptTokens = event.InputTokens
		stats.CompletionTokens = event.OutputTokens
		stats.CacheReadTokens = event.CachedTokens
		stats.CachedTokens = event.CachedTokens
		stats.CacheWriteTokens = event.CacheWriteTokens
		stats.ReasoningTokens = event.ReasoningTokens
		stats.UsageSource = "upstream"
		if event.FinishReason == "error" {
			stats.UpstreamTerminal = "error"
			return executor.ClassifyUpstreamBody(0, payload)
		}
		stats.SawDone = true
		stats.UpstreamTerminal = "done"
		stats.DownstreamDone = true
		stats.DownstreamTerminal, stats.FlushState = "done", "ok"
		return nil
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			// The first successfully relayed terminal event settles the
			// request; an error reading beyond it cannot change that result.
			if err := flush(); err != nil || stats.SawDone {
				return stats, err
			}
			continue
		}
		frame = append(frame, line)
	}
	if err := scanner.Err(); err != nil {
		stats.UpstreamTerminal = "eof"
		return stats, executor.StreamReadError(err)
	}
	if err := flush(); err != nil || stats.SawDone {
		return stats, err
	}
	stats.UpstreamTerminal = "eof"
	return stats, executor.StreamIncompleteError()
}

// sanitizeNativeFailureFrame replaces an upstream failure message before the
// frame reaches the client. Native Responses is otherwise a verbatim relay, so
// this is the one place where an upstream error body must be rewritten rather
// than passed through. The event shape is preserved where possible; malformed
// or unexpected payloads fall back to a protocol-shaped error event.
func sanitizeNativeFailureFrame(eventName, data string, classified executor.Classified) string {
	message := executor.PublicErrorMessage(classified)
	code := publicNativeErrorCode(classified.Code)
	payload := strings.TrimSpace(data)
	var object map[string]any
	if json.Unmarshal([]byte(payload), &object) == nil {
		eventType, _ := object["type"].(string)
		if strings.EqualFold(strings.TrimSpace(eventName), "response.failed") || eventType == "response.failed" {
			response, _ := object["response"].(map[string]any)
			if response == nil {
				response = map[string]any{}
				object["response"] = response
			}
			response["status"] = "failed"
			errorObject, _ := response["error"].(map[string]any)
			if errorObject == nil {
				errorObject = map[string]any{}
				response["error"] = errorObject
			}
			errorObject["message"] = message
			errorObject["code"] = code
			object["type"] = "response.failed"
			encoded, err := json.Marshal(object)
			if err == nil {
				return "event: response.failed\ndata: " + string(encoded)
			}
		}
	}
	errorType := strings.TrimSpace(classified.Type)
	if errorType == "" {
		errorType = "api_error"
	}
	encoded, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errorType,
			"code":    code,
			"message": message,
		},
	})
	return "event: error\ndata: " + string(encoded)
}

func publicNativeErrorCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" {
		return "upstream_error"
	}
	for _, r := range code {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			continue
		}
		return "upstream_error"
	}
	if len(code) > 64 {
		return "upstream_error"
	}
	return code
}

// restoreNativeFrameToolNames returns the frame to write. Without a mapping, or
// when the payload holds none of the flattened names, the original lines are
// returned untouched so passthrough stays verbatim. A frame that does need a
// rewrite is re-encoded with UseNumber so numeric fields keep their text.
func restoreNativeFrameToolNames(frame []string, data string, names map[string]translate.ResponseToolName) string {
	original := strings.Join(frame, "\n") + "\n\n"
	if len(names) == 0 || !frameMentionsToolName(data, names) {
		return original
	}
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.UseNumber()
	var payload any
	if decoder.Decode(&payload) != nil {
		return original
	}
	translate.RestoreResponseToolNames(payload, names)
	encoded, err := json.Marshal(payload)
	if err != nil {
		return original
	}
	var out strings.Builder
	for _, line := range frame {
		if !strings.HasPrefix(strings.TrimSuffix(line, "\r"), "data:") {
			out.WriteString(line)
			out.WriteString("\n")
		}
	}
	out.WriteString("data: ")
	out.Write(encoded)
	out.WriteString("\n\n")
	return out.String()
}

func frameMentionsToolName(data string, names map[string]translate.ResponseToolName) bool {
	for flat := range names {
		if strings.Contains(data, flat) {
			return true
		}
	}
	return false
}
