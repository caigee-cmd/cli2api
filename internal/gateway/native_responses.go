package gateway

import (
	"bufio"
	"encoding/json"
	"fmt"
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
// when a buffered tool frame or the terminal response violates the request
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
	// Native Responses normally relays frames as they arrive. A tool item is
	// different: its argument events carry the client-visible tool payload, and
	// earlier completed frames must remain valid even when the terminal snapshot
	// repairs them. Buffer from the first tool event through the terminal so a
	// rejected turn never delivers tool arguments it cannot retract. Text
	// frames after the tool starts are held with it to preserve stream order.
	var pending []string
	buffering := false
	tracker := &nativeToolTracker{}

	// nativeToolTracker reassembles tool items from the frames that will
	// actually be flushed. Validating only the terminal snapshot is not enough:
	// an earlier output_item.done can carry arguments the terminal happens to
	// repair, and an incomplete terminal can still contain a call. Every
	// completed call must validate against the request before any buffered
	// frame is released.
	writeChunk := func(output string) error {
		if _, err := io.WriteString(writer, output); err != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			return &StreamRelayWriteError{err: err}
		}
		return nil
	}
	flushPending := func() error {
		for _, output := range pending {
			if err := writeChunk(output); err != nil {
				pending = nil
				return err
			}
		}
		pending = nil
		buffering = false
		return nil
	}
	flush := func() error {
		if len(frame) == 0 {
			return nil
		}
		eventName, data := parseSSEFrame(frame)
		classifiedErr := classifyStreamSSEError(eventName, data)
		event, eventOK := translate.ParseResponsesEvent(data)
		if eventOK {
			tracker.observe(event, data)
		}
		terminalSuccess := eventOK && event.Terminal && event.FinishReason != "error"
		if terminalSuccess {
			if validateErr := validateNativeBufferedToolOutput(tracker, event, canonical); validateErr != nil {
				pending = nil
				buffering = false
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
		if classifiedErr != nil {
			pending = nil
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
			return classifiedErr
		}
		if eventOK && event.Terminal && event.FinishReason == "error" {
			// A failed terminal is an exit frame, not a successful turn. Drop
			// buffered tool events before relaying the failure.
			pending = nil
			buffering = false
			frame = nil
			if err := writeChunk(output); err != nil {
				return err
			}
			stats.DownstreamTerminal, stats.FlushState = "error", "ok"
		} else if terminalSuccess {
			if err := flushPending(); err != nil {
				frame = nil
				return err
			}
			frame = nil
			if err := writeChunk(output); err != nil {
				return err
			}
		} else if buffering || (eventOK && nativeToolEvent(event, data)) {
			buffering = true
			pending = append(pending, output)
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

// nativeToolEvent reports whether an upstream Responses event carries a tool
// item or tool arguments. These frames must not reach the client until the
// terminal response has passed canonical validation.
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
	if event.Type != "response.output_item.added" && event.Type != "response.output_item.done" {
		return false
	}
	var envelope struct {
		Item struct {
			Type string `json:"type"`
		} `json:"item"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(data)), &envelope) != nil {
		return false
	}
	switch envelope.Item.Type {
	case "function_call", "custom_tool_call", "local_shell_call", "mcp_call":
		return true
	}
	return false
}

type nativeTrackedCall struct {
	key       string
	itemID    string
	callID    string
	name      string
	itemType  string
	arguments string
	input     string
	completed bool
}

type nativeToolTracker struct {
	calls     map[string]*nativeTrackedCall
	aliases   map[string]string
	order     []string
	snapshots []nativeToolSnapshot
}

type nativeToolSnapshot struct {
	key       string
	name      string
	itemType  string
	arguments string
	input     string
}

type nativeToolFrame struct {
	Type        string          `json:"type"`
	ItemID      string          `json:"item_id"`
	CallID      string          `json:"call_id"`
	OutputIndex *int            `json:"output_index"`
	Delta       string          `json:"delta"`
	Arguments   string          `json:"arguments"`
	Input       json.RawMessage `json:"input"`
	Item        *struct {
		ID        string          `json:"id"`
		CallID    string          `json:"call_id"`
		Type      string          `json:"type"`
		Name      string          `json:"name"`
		Arguments string          `json:"arguments"`
		Input     json.RawMessage `json:"input"`
	} `json:"item"`
}

func (t *nativeToolTracker) observe(event translate.ResponsesEvent, data string) {
	if t.calls == nil {
		t.calls = make(map[string]*nativeTrackedCall)
		t.aliases = make(map[string]string)
	}
	var frame nativeToolFrame
	if json.Unmarshal([]byte(strings.TrimSpace(data)), &frame) != nil {
		return
	}
	switch event.Type {
	case "response.output_item.added", "response.output_item.done":
		if frame.Item == nil || (frame.Item.Type != "function_call" && frame.Item.Type != "custom_tool_call") {
			return
		}
		call := t.call(frame.Item.ID, frame.Item.CallID, frame.OutputIndex)
		if call == nil {
			return
		}
		if frame.Item.Name != "" {
			call.name = frame.Item.Name
		}
		if frame.Item.Type != "" {
			call.itemType = frame.Item.Type
		}
		if event.Type == "response.output_item.done" {
			call.arguments = frame.Item.Arguments
			call.input = nativeInputText(frame.Item.Input)
			call.completed = true
			t.recordSnapshot(call)
		}
	case "response.function_call_arguments.delta":
		call := t.call(frame.ItemID, frame.CallID, frame.OutputIndex)
		if call != nil {
			call.itemType = "function_call"
			call.arguments += frame.Delta
		}
	case "response.function_call_arguments.done":
		call := t.call(frame.ItemID, frame.CallID, frame.OutputIndex)
		if call != nil {
			call.itemType = "function_call"
			call.arguments = frame.Arguments
			call.completed = true
			t.recordSnapshot(call)
		}
	case "response.custom_tool_call_input.delta":
		call := t.call(frame.ItemID, frame.CallID, frame.OutputIndex)
		if call != nil {
			call.itemType = "custom_tool_call"
			call.input += frame.Delta
		}
	case "response.custom_tool_call_input.done":
		call := t.call(frame.ItemID, frame.CallID, frame.OutputIndex)
		if call != nil {
			call.itemType = "custom_tool_call"
			call.input = nativeInputText(frame.Input)
			call.completed = true
			t.recordSnapshot(call)
		}
	}
}

func (t *nativeToolTracker) recordSnapshot(call *nativeTrackedCall) {
	if call == nil {
		return
	}
	t.snapshots = append(t.snapshots, nativeToolSnapshot{
		key: call.key, name: call.name, itemType: call.itemType,
		arguments: call.arguments, input: call.input,
	})
}

func (t *nativeToolTracker) call(itemID, callID string, outputIndex *int) *nativeTrackedCall {
	for _, alias := range []string{itemID, callID} {
		if alias == "" {
			continue
		}
		if key, ok := t.aliases[alias]; ok {
			call := t.calls[key]
			if call != nil {
				if call.itemID == "" {
					call.itemID = itemID
				}
				if call.callID == "" {
					call.callID = callID
				}
			}
			return call
		}
	}
	key := itemID
	if key == "" {
		key = callID
	}
	if key == "" && outputIndex != nil {
		key = fmt.Sprintf("index:%d", *outputIndex)
	}
	if key == "" {
		return nil
	}
	call := t.calls[key]
	if call == nil {
		call = &nativeTrackedCall{key: key}
		t.calls[key] = call
		t.order = append(t.order, key)
	}
	if call.itemID == "" {
		call.itemID = itemID
	}
	if call.callID == "" {
		call.callID = callID
	}
	if itemID != "" {
		t.aliases[itemID] = key
	}
	if callID != "" {
		t.aliases[callID] = key
	}
	return call
}

func nativeTerminalCalls(raw json.RawMessage) nativeTerminalCallSet {
	var document struct {
		Output []struct {
			ID        string          `json:"id"`
			Type      string          `json:"type"`
			Name      string          `json:"name"`
			Arguments string          `json:"arguments"`
			Input     json.RawMessage `json:"input"`
			CallID    string          `json:"call_id"`
		} `json:"output"`
	}
	set := nativeTerminalCallSet{byID: make(map[string]nativeTerminalCall), byCallID: make(map[string]nativeTerminalCall)}
	if json.Unmarshal(raw, &document) != nil {
		return set
	}
	for _, item := range document.Output {
		if item.Type != "function_call" && item.Type != "custom_tool_call" {
			continue
		}
		call := nativeTerminalCall{
			name: item.Name, itemType: item.Type, arguments: item.Arguments, input: nativeInputText(item.Input),
		}
		if item.ID != "" {
			set.byID[item.ID] = call
		}
		if item.CallID != "" {
			set.byCallID[item.CallID] = call
		}
	}
	return set
}

type nativeTerminalCall struct {
	name      string
	itemType  string
	arguments string
	input     string
}

type nativeTerminalCallSet struct {
	byID     map[string]nativeTerminalCall
	byCallID map[string]nativeTerminalCall
}

func (s nativeTerminalCallSet) lookup(itemID, callID string) (nativeTerminalCall, bool) {
	if call, ok := s.byID[itemID]; ok {
		return call, true
	}
	if call, ok := s.byCallID[callID]; ok {
		return call, true
	}
	return nativeTerminalCall{}, false
}

func (t *nativeToolTracker) validate(request toolcall.Request, response json.RawMessage, finish string) error {
	if len(t.order) > 0 && finish == "length" {
		return fmt.Errorf("tool calls were buffered from an incomplete turn")
	}
	// Each completed frame is a delivered frame. Validate the snapshot it
	// contained, not just the final call state: a later output_item.done must
	// not be allowed to repair an earlier invalid arguments.done.
	for _, snapshot := range t.snapshots {
		if err := validateNativeCall(request, snapshot.name, snapshot.itemType, snapshot.arguments, snapshot.input); err != nil {
			return err
		}
	}
	terminal := nativeTerminalCalls(response)
	for _, key := range t.order {
		call := t.calls[key]
		if call == nil || call.completed {
			continue
		}
		// An added/delta-only frame is not a completed call by itself. The
		// terminal snapshot must supply the matching final call; otherwise the
		// start frame announced something the upstream never finished.
		completed, ok := terminal.lookup(call.itemID, call.callID)
		if !ok {
			return fmt.Errorf("tool call %q was announced but never completed", call.name)
		}
		if err := validateNativeCall(request, completed.name, completed.itemType, completed.arguments, completed.input); err != nil {
			return err
		}
	}
	return nil
}

func validateNativeCall(request toolcall.Request, name, itemType, arguments, input string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("tool call %q has no name", name)
	}
	spec, ok := nativeToolSpec(request, name)
	if !ok {
		return fmt.Errorf("tool %q was returned without being declared", name)
	}
	if itemType == "custom_tool_call" {
		encoded, err := json.Marshal(map[string]string{"input": input})
		if err != nil {
			return err
		}
		arguments = string(encoded)
	}
	if _, _, err := toolcall.ValidateArguments(spec, arguments, toolcall.RepairSafe); err != nil {
		return fmt.Errorf("tool call %q arguments are invalid: %w", name, err)
	}
	return nil
}

func validateNativeBufferedToolOutput(tracker *nativeToolTracker, event translate.ResponsesEvent, request toolcall.Request) error {
	if err := validateNativeResponsesToolOutput(event.Response, request); err != nil {
		return err
	}
	if event.FinishReason == "length" && nativeTerminalHasToolCall(event.Response) {
		return fmt.Errorf("incomplete native response cannot deliver a tool call")
	}
	return tracker.validate(request, event.Response, event.FinishReason)
}

func nativeTerminalHasToolCall(raw json.RawMessage) bool {
	var document struct {
		Output []struct {
			Type string `json:"type"`
		} `json:"output"`
	}
	if json.Unmarshal(raw, &document) != nil {
		return false
	}
	for _, item := range document.Output {
		if item.Type == "function_call" || item.Type == "custom_tool_call" {
			return true
		}
	}
	return false
}

func nativeInputText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw)
}

func nativeToolSpec(request toolcall.Request, name string) (toolcall.Spec, bool) {
	for _, spec := range request.Specs {
		if spec.Name == name || spec.OriginalName == name {
			return spec, true
		}
	}
	return toolcall.Spec{}, false
}
