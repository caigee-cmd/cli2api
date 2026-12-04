package gateway

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// RelayNativeResponsesStream relays an upstream OpenAI Responses SSE body
// while observing the frames needed for accounting: first-token timing,
// terminal status, and token usage. It writes no events of its own except one:
// when a buffered tool frame or the terminal response violates the request
// contract, the success terminal is replaced with a structured error.
//
// Frames are relayed verbatim except for one rewrite: when names is non-empty,
// flattened namespace tool names (the form providers receive) are restored to
// the caller's namespace + name on function_call items, exactly as the
// compatibility relay does. Frames that carry no such tool call stay
// byte-for-byte.
type nativeDeliveryPlan struct {
	calls  []toolcall.NativeCall
	frames []string
}

// nativeToolValidationError keeps a native contract violation out of the
// account-health path. The stream has already been accepted, so it is a failed
// turn, not an unavailable account; the executor must record it as a client /
// upstream tool-contract error. The error is still terminal for the relay.
func nativeToolValidationError(err error) error {
	if err == nil {
		return nil
	}
	var execution *executor.ExecutionError
	if errors.As(err, &execution) {
		return err
	}
	return executor.NewExecutionError(executor.Classified{
		Kind:    accounts.KindInvalidRequest,
		Status:  http.StatusBadGateway,
		Code:    "invalid_upstream_tool_call",
		Type:    "api_error",
		Message: "native tool delivery failed validation",
	}, err)
}

func RelayNativeResponsesStream(writer io.Writer, body io.Reader, names map[string]translate.ResponseToolName, requests ...toolcall.Request) (StreamRelayStats, error) {
	return relayNativeResponsesStream(writer, body, names, toolcall.DefaultNativeLimits(), requests...)
}

func relayNativeResponsesStream(writer io.Writer, body io.Reader, names map[string]translate.ResponseToolName, limits toolcall.NativeLimits, requests ...toolcall.Request) (StreamRelayStats, error) {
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
	// Native Responses normally relays frames as they arrive. A tool item is
	// different: its argument events carry the client-visible tool payload, and
	// earlier completed frames must remain valid even when the terminal snapshot
	// repairs them. Buffer from the first tool event through the terminal so a
	// rejected turn never delivers tool arguments it cannot retract. Text
	// frames after the tool starts are held with it to preserve stream order.
	var pending []string
	pendingBytes := 0
	pendingClientTool := false
	buffering := false
	validator := toolcall.NewNativeTurn(canonical, limits)

	writeChunk := func(output string) error {
		n, err := writer.Write([]byte(output))
		if err != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			return &StreamRelayWriteError{err: err}
		}
		if n < len(output) {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			return &StreamRelayWriteError{err: io.ErrShortWrite}
		}
		return nil
	}
	// nativeDeliveryPlan is constructed only after NativeTurn.Finish accepted
	// the whole round. The relay writes tool-bearing frames through this plan,
	// never through the staging slice directly.
	writeDelivery := func(delivery *toolcall.NativeDelivery, frames []string) error {
		plan := &nativeDeliveryPlan{calls: delivery.Calls, frames: frames}
		pending = nil
		pendingBytes = 0
		pendingClientTool = false
		buffering = false
		for _, output := range plan.frames {
			if err := writeChunk(output); err != nil {
				return err
			}
		}
		return nil
	}
	failPending := func(err error) error {
		pending = nil
		pendingBytes = 0
		pendingClientTool = false
		buffering = false
		stats.UpstreamTerminal = "error"
		stats.FinishReason = "error"
		stats.DownstreamTerminal, stats.FlushState = "error", "ok"
		err = nativeToolValidationError(err)
		if writeErr := writeResponsesStreamError(writer, err); writeErr != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			return writeErr
		}
		return err
	}
	flush := func() error {
		if len(frame) == 0 {
			return nil
		}
		eventName, data := parseSSEFrame(frame)
		classifiedErr := classifyStreamSSEError(eventName, data)
		event, eventOK := translate.ParseResponsesEvent(data)
		if !eventOK {
			trimmed := strings.TrimSpace(data)
			if trimmed != "" && trimmed != "[DONE]" {
				frame = nil
				return failPending(fmt.Errorf("native Responses stream carried an invalid event frame"))
			}
		}
		if eventOK {
			observeName := eventName
			if observeName == "message" {
				// parseSSEFrame supplies "message" when the frame had no event:
				// field. Native Responses payloads carry their own type, and a
				// data-only terminal must not be rejected as an event-name
				// conflict.
				observeName = ""
			}
			if validateErr := validator.Observe(observeName, []byte(data)); validateErr != nil {
				frame = nil
				return failPending(validateErr)
			}
		}
		terminalSuccess := eventOK && event.Terminal && event.FinishReason != "error"
		var delivery *toolcall.NativeDelivery
		if terminalSuccess {
			var validateErr error
			delivery, validateErr = validator.Finish(event.Response, event.FinishReason)
			if validateErr != nil {
				frame = nil
				return failPending(validateErr)
			}
			if pendingClientTool && (delivery == nil || len(delivery.Calls) == 0) {
				frame = nil
				return failPending(fmt.Errorf("native tool suffix has no validated client call"))
			}
		}
		output := restoreNativeFrameToolNames(frame, data, names)
		failure := classifiedErr
		if failure == nil && eventOK && event.Terminal && event.FinishReason == "error" {
			failure = executor.ClassifyUpstreamBody(0, data)
		}
		if failure != nil {
			// Native Responses frames are otherwise relayed verbatim, but an
			// upstream failure frame is an error exit: its message must never
			// carry an upstream body or credential to the client.
			output = sanitizeNativeFailureFrame(executor.ClassifyError(failure))
		}
		if failure != nil {
			pending = nil
			pendingBytes = 0
			pendingClientTool = false
			buffering = false
			frame = nil
			if err := writeChunk(output); err != nil {
				return err
			}
			// This error frame is already on the wire. Mark it terminal so the
			// handler does not synthesize another failure frame.
			stats.FinishReason = "error"
			stats.UpstreamTerminal = "error"
			stats.DownstreamTerminal, stats.FlushState = "error", "ok"
			return failure
		}
		if eventOK && event.Terminal && event.FinishReason == "error" {
			// A failed terminal is an exit frame, not a successful turn. Drop
			// buffered tool events before relaying the failure.
			pending = nil
			pendingBytes = 0
			pendingClientTool = false
			buffering = false
			frame = nil
			if err := writeChunk(output); err != nil {
				return err
			}
			stats.DownstreamTerminal, stats.FlushState = "error", "ok"
		} else if terminalSuccess {
			if err := writeDelivery(delivery, pending); err != nil {
				frame = nil
				return err
			}
			frame = nil
			if err := writeChunk(output); err != nil {
				return err
			}
		} else if buffering || (eventOK && nativeToolEvent(event, data)) {
			if len(pending)+1 > limits.MaxFrames || pendingBytes+len(output) > limits.MaxBufferedBytes {
				frame = nil
				return failPending(fmt.Errorf("native tool suffix exceeded its buffer limit"))
			}
			buffering = true
			pending = append(pending, output)
			pendingBytes += len(output)
			if eventOK && nativeClientToolEvent(event, data) {
				pendingClientTool = true
			}
			frame = nil
		} else {
			frame = nil
			if err := writeChunk(output); err != nil {
				return err
			}
		}
		if !eventOK {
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
			return executor.ClassifyUpstreamBody(0, data)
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
	// A trailing frame without its terminating blank line is only rejected when
	// it is not a complete terminal event. Tool suffixes that never received a
	// terminal must not be flushed as success; a trailing terminal frame is
	// still handed to flush(), which validates the buffered tools before any
	// bytes are written.
	if len(frame) > 0 {
		_, data := parseSSEFrame(frame)
		event, ok := translate.ParseResponsesEvent(data)
		if !ok || !event.Terminal {
			pending = nil
			pendingBytes = 0
			pendingClientTool = false
			buffering = false
			frame = nil
			stats.UpstreamTerminal = "eof"
			return stats, executor.StreamIncompleteError()
		}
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
func sanitizeNativeFailureFrame(classified executor.Classified) string {
	message := executor.PublicErrorMessage(classified)
	code := publicNativeErrorCode(classified.Code)
	errorType := strings.TrimSpace(classified.Type)
	if errorType == "" {
		errorType = "api_error"
	}
	// A failed terminal must never carry the upstream response object: it can
	// contain unvalidated function_call items, tool arguments, or credentials.
	// Rebuild a minimal failure envelope instead of editing the original in
	// place, so response.output and any unknown fields are dropped wholesale.
	encoded, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    errorType,
			"code":    code,
			"message": message,
		},
	})
	return "event: error" + "\n" + "data: " + string(encoded) + "\n\n"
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

// nativeToolEvent reports whether an upstream Responses event carries a tool
// item or tool arguments. These frames must not reach the client until the
// terminal response has passed canonical validation.
func nativeClientToolEvent(event translate.ResponsesEvent, data string) bool {
	switch event.Type {
	case "response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.custom_tool_call_input.delta",
		"response.custom_tool_call_input.done":
		return true
	}
	var envelope struct {
		Item struct {
			Type string `json:"type"`
		} `json:"item"`
		Response struct {
			Output []struct {
				Type string `json:"type"`
			} `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(data)), &envelope) != nil {
		return false
	}
	if envelope.Item.Type == "function_call" || envelope.Item.Type == "custom_tool_call" {
		return true
	}
	for _, item := range envelope.Response.Output {
		if item.Type == "function_call" || item.Type == "custom_tool_call" {
			return true
		}
	}
	return false
}

func nativeToolEvent(event translate.ResponsesEvent, data string) bool {
	switch event.Type {
	case "response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.custom_tool_call_input.delta",
		"response.custom_tool_call_input.done":
		return true
	}
	if strings.Contains(event.Type, "mcp_call") {
		return true
	}
	var envelope struct {
		Item struct {
			Type string `json:"type"`
		} `json:"item"`
		Response struct {
			Output []struct {
				Type string `json:"type"`
			} `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(data)), &envelope) != nil {
		return false
	}
	if strings.HasSuffix(envelope.Item.Type, "_call") {
		return true
	}
	for _, item := range envelope.Response.Output {
		if strings.HasSuffix(item.Type, "_call") || item.Type == "function_call" || item.Type == "custom_tool_call" {
			return true
		}
	}
	return false
}
