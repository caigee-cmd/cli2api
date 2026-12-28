package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func RelayOpenAIStream(w http.ResponseWriter, body io.Reader) (stats StreamRelayStats, returnErr error) {
	return RelayOpenAIStreamWithToolNames(w, body, nil)
}

// RelayOpenAIStreamWithToolNames is RelayOpenAIStream plus the request-local
// function-name restore map. Upstream receives portable names; the client must
// see the names it declared.
func RelayOpenAIStreamWithToolNames(w http.ResponseWriter, body io.Reader, toolNames map[string]string) (stats StreamRelayStats, returnErr error) {
	return relayOpenAIStreamWithUsageSource(w, body, toolNames, "")
}

// relayOpenAIStreamWithUsageSource is the shared relay implementation. The
// defaultUsageSource labels usage frames that omit source without rewriting the
// client-visible bytes; empty preserves sourceless (estimated) usage.
func relayOpenAIStreamWithUsageSource(w http.ResponseWriter, body io.Reader, toolNames map[string]string, defaultUsageSource string) (stats StreamRelayStats, returnErr error) {
	countedBody := &countingReader{Reader: body}
	defer func() { stats.BytesRead = countedBody.Bytes() }()
	var writer io.Writer = w
	if flusher, ok := w.(http.Flusher); ok {
		writer = StreamFlushWriter{W: w, F: flusher}
	}

	scanBuf := stream.AcquireScanBuf()
	defer stream.ReleaseScanBuf(scanBuf)
	scanner := bufio.NewScanner(countedBody)
	scanner.Buffer(*scanBuf, maxSSELineSize)
	sawDone := false
	// Visible output must arrive before the upstream terminal frame. Snapshot
	// it at the first [DONE] so a trailing content/tool frame cannot rescue an
	// otherwise empty terminal stream.
	sawOutputBeforeDone := false
	var frame []string
	var out []byte
	var streamErr error
	normalizer := newOpenAIToolNormalizer()
	argsFlushed := false

	markOutput := func() {
		stats.SawOutput = true
		if stats.FirstTokenAt == nil {
			now := time.Now()
			stats.FirstTokenAt = &now
		}
	}

	flushToolArguments := func() error {
		if argsFlushed {
			return nil
		}
		argsFlushed = true
		frames := normalizer.flushFrames()
		if len(frames) == 0 {
			return nil
		}
		if normalizer.changed {
			log.Printf("tool call arguments normalized stream=chat_completion calls=%d finish_reason=%q", len(frames), normalizer.finish)
		}
		for _, payload := range frames {
			encoded, err := json.Marshal(payload)
			if err != nil {
				continue
			}
			if _, err := io.WriteString(writer, "data: "+string(encoded)+"\n\n"); err != nil {
				return newStreamWriteError(err)
			}
		}
		return nil
	}
	noteFinish := func(finishBefore string) error {
		if normalizer.finish == "" {
			return nil
		}
		stats.FinishReason = normalizer.finish
		if sawDone && normalizer.finish != finishBefore {
			stats.DoneBeforeFinish = true
		}
		return flushToolArguments()
	}

	flushFrame := func() error {
		if len(frame) == 0 {
			return nil
		}
		eventName, data := parseSSEFrame(frame)
		stats.SSEEventCount++
		stats.LastEvent = eventName
		if classifiedErr := classifyStreamSSEError(eventName, data); classifiedErr != nil {
			if streamErr == nil {
				streamErr = classifiedErr
			}
			if err := writeStructuredStreamError(writer, classifiedErr); err != nil {
				return err
			}
			frame = nil
			// One terminal error is enough; stop before relaying any trailing
			// frames as if the stream had recovered.
			return classifiedErr
		}
		dataLineCount := 0
		for _, rawLine := range frame {
			line := strings.TrimSuffix(rawLine, "\r")
			if strings.HasPrefix(line, "data:") || line == "data" {
				dataLineCount++
			}
		}
		fullPayload := strings.TrimSpace(data)
		completePayload := dataLineCount > 1 && fullPayload != "" && fullPayload != "[DONE]" && json.Valid([]byte(fullPayload))
		completeDataRewritten := ""
		dropCompleteData := false
		if completePayload {
			finishBefore := normalizer.finish
			needsToolArgs := frameMentionsOpenAIToolArgs(fullPayload)
			needsNameRestore := len(toolNames) > 0 && frameMentionsChatToolName(fullPayload, toolNames)
			mustRewrite := needsNameRestore || strings.Contains(fullPayload, `"tool_calls"`)
			if needsToolArgs || needsNameRestore {
				var decoded map[string]any
				if json.Unmarshal([]byte(fullPayload), &decoded) == nil {
					if _, ok := decoded["choices"]; ok {
						if needsNameRestore {
							restoreOpenAIStreamToolNames(decoded, toolNames)
						}
						if relayed := normalizer.absorb(decoded); relayed == nil {
							dropCompleteData = true
						} else if mustRewrite {
							if encoded, err := json.Marshal(relayed); err == nil {
								completeDataRewritten = string(encoded)
							}
						}
						if err := noteFinish(finishBefore); err != nil {
							return err
						}
					}
				}
			}
			if !stats.SawOutput && SSEDeltaHasToken("data: "+fullPayload) {
				markOutput()
			}
		}
		// Standards-compliant multi-line data fields form one payload. Valid JSON
		// is processed once above. If joined data is not valid JSON, retain the
		// legacy per-line behavior for nonconforming upstreams that send multiple
		// complete payloads without a blank-line separator between them.
		// Compact in place: the frame slice belongs to this relay, so dropping
		// blank lines and trimming the CR does not need a second slice per
		// frame. One frame is one upstream event, so this runs per token.
		kept := 0
		completeDataWritten := false
	nextLine:
		for _, rawLine := range frame {
			line := strings.TrimSuffix(rawLine, "\r")
			if strings.TrimSpace(line) == "" {
				continue
			}
			if strings.HasPrefix(line, "data:") || line == "data" {
				if completePayload {
					if dropCompleteData {
						continue nextLine
					}
					if completeDataRewritten != "" {
						if !completeDataWritten {
							frame[kept] = "data: " + completeDataRewritten
							kept++
							completeDataWritten = true
						}
						continue nextLine
					}
					frame[kept] = line
					kept++
					continue nextLine
				}
				payload := ""
				if line != "data" {
					payload = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				}
				if payload == "[DONE]" {

					if err := flushToolArguments(); err != nil {
						return err
					}
					if !sawDone {
						sawOutputBeforeDone = stats.SawOutput
					}
					sawDone = true
					stats.SawDone = true
					stats.SawUpstreamDone = true
				} else if payload != "" {
					// Detect output on the original frame: tool normalization
					// may remove tool_calls and rewrite the line before it is
					// written, but the tokens were still produced. Once output
					// has been observed, skip the JSON probe on every later
					// content frame to keep the hot path allocation-free.
					sawToken := !stats.SawOutput && SSEDeltaHasToken(line)
					// Decode/remarsal only when the frame may need tool-args
					// normalization, finish-triggered flush, or tool-name restore.
					// Content/reasoning deltas stay byte-for-byte (same idea as the
					// Anthropic SSE tool-name gate).
					needsToolArgs := frameMentionsOpenAIToolArgs(payload)
					needsNameRestore := len(toolNames) > 0 && frameMentionsChatToolName(payload, toolNames)
					if needsToolArgs || needsNameRestore {
						finishBefore := normalizer.finish
						var decoded map[string]any
						if json.Unmarshal([]byte(payload), &decoded) == nil {
							if _, ok := decoded["choices"]; ok {
								if needsNameRestore {
									restoreOpenAIStreamToolNames(decoded, toolNames)
								}
								if relayed := normalizer.absorb(decoded); relayed == nil {
									if err := noteFinish(finishBefore); err != nil {
										return err
									}
									if sawToken {
										markOutput()
									}
									continue nextLine
								} else if encoded, err := json.Marshal(relayed); err == nil {
									line = "data: " + string(encoded)
								}
								if err := noteFinish(finishBefore); err != nil {
									return err
								}
							}
						}
					}
					if sawToken {
						markOutput()
					}
				}
			}
			frame[kept] = line
			kept++
		}
		lines := frame[:kept]
		if completePayload {
			if stream.StringMayCarryFinishReason(fullPayload) {
				if fr := SSEDeltaFinishReason("data: " + fullPayload); fr != "" {
					stats.FinishReason = fr
					if sawDone {
						stats.DoneBeforeFinish = true
					}
				}
			}
			if stream.StringMayCarryUsage(fullPayload) {
				if usage, ok := parseStreamUsagePayloadWithSource([]byte(fullPayload), defaultUsageSource); ok {
					usage.FirstTokenAt = stats.FirstTokenAt
					usage.SSEEventCount = stats.SSEEventCount
					usage.BytesRead = stats.BytesRead
					usage.LastEvent = stats.LastEvent
					stats.MergeUsage(usage)
					stats.FirstTokenAt = usage.FirstTokenAt
					stats.SSEEventCount = usage.SSEEventCount
					stats.BytesRead = usage.BytesRead
					stats.LastEvent = usage.LastEvent
					// MergeUsage already keeps the earlier finish reason when
					// this frame has none; assigning it unconditionally used to
					// wipe a finish_reason that arrived in the same chunk as
					// usage and turned a complete turn into a 502.
					if usage.FinishReason != "" {
						stats.FinishReason = usage.FinishReason
					}
				}
			}
		} else {
			for _, line := range lines {
				// Cheap byte gates before the JSON decoders: a plain content delta
				// carries neither member, and decoding it twice per token was the
				// largest avoidable cost on the OpenAI relay path.
				if stream.StringMayCarryFinishReason(line) {
					if fr := SSEDeltaFinishReason(line); fr != "" {
						stats.FinishReason = fr
						if sawDone {
							stats.DoneBeforeFinish = true
						}
					}
				}
				if stream.StringMayCarryUsage(line) {
					if usage, ok := parseStreamUsageLineWithSource(line, defaultUsageSource); ok {
						usage.FirstTokenAt = stats.FirstTokenAt
						usage.SSEEventCount = stats.SSEEventCount
						usage.BytesRead = stats.BytesRead
						usage.LastEvent = stats.LastEvent
						stats.MergeUsage(usage)
						stats.FirstTokenAt = usage.FirstTokenAt
						stats.SSEEventCount = usage.SSEEventCount
						stats.BytesRead = usage.BytesRead
						stats.LastEvent = usage.LastEvent
						if usage.FinishReason != "" {
							stats.FinishReason = usage.FinishReason
						}
					}
				}
			}
		}
		// Reuse one outbound buffer for the whole stream instead of building a
		// joined string plus a second "\n\n" copy on every frame.
		out = out[:0]
		for _, line := range lines {
			out = append(out, line...)
			out = append(out, '\n')
		}
		out = append(out, '\n')
		if _, err := writer.Write(out); err != nil {
			return newStreamWriteError(err)
		}
		frame = frame[:0]
		return nil
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flushFrame(); err != nil {
				return stats, err
			}
			continue
		}
		frame = append(frame, line)
	}
	if err := scanner.Err(); err != nil {
		if streamErr != nil {
			return stats, streamErr
		}
		streamErr := executor.StreamReadError(err)
		if writeErr := writeStructuredStreamError(writer, streamErr); writeErr != nil {
			return stats, writeErr
		}
		return stats, streamErr
	}
	if err := flushFrame(); err != nil {
		return stats, err
	}
	if streamErr != nil {
		return stats, streamErr
	}
	if sawDone && (!sawOutputBeforeDone || stats.DoneBeforeFinish) {
		streamErr := executor.StreamIncompleteError()
		if writeErr := writeStructuredStreamError(writer, streamErr); writeErr != nil {
			return stats, writeErr
		}
		return stats, streamErr
	}
	if !sawDone {
		if stats.FinishReason != "" && stats.SawOutput {
			// finish_reason without [DONE]: salvage only when tool arguments are
			// complete enough to flush. Truncated/invented-empty tool turns stay
			// incomplete so clients do not treat a fake [DONE] as success.
			if normalizer.hasIncompleteTools() {
				streamErr := executor.StreamIncompleteError()
				if writeErr := writeStructuredStreamError(writer, streamErr); writeErr != nil {
					return stats, writeErr
				}
				return stats, streamErr
			}
			sawDone = true
			stats.SawDone = true
			stats.GatewaySynthesizedDone = true
			if err := flushToolArguments(); err != nil {
				return stats, err
			}
			if _, err := io.WriteString(writer, "data: [DONE]\n\n"); err != nil {
				return stats, newStreamWriteError(err)
			}
			return stats, nil
		}
		streamErr := executor.StreamIncompleteError()
		if writeErr := writeStructuredStreamError(writer, streamErr); writeErr != nil {
			return stats, writeErr
		}
		return stats, streamErr
	}
	return stats, nil
}

// frameMentionsOpenAIToolArgs is the cheap gate before unmarshaling an OpenAI
// chat-completions SSE data payload for the tool-args normalizer. Content and
// reasoning deltas without tool_calls/arguments stay verbatim; a non-null
// finish_reason still enters so withheld arguments can flush before the
// terminal frame (null finish_reason is the common content-chunk case).
func frameMentionsOpenAIToolArgs(data string) bool {
	if strings.Contains(data, `"tool_calls"`) || strings.Contains(data, `"arguments"`) {
		return true
	}
	return strings.Contains(data, `"finish_reason":"`) || strings.Contains(data, `"finish_reason": "`)
}

func restoreOpenAIStreamToolNames(payload map[string]any, names map[string]string) {
	if len(names) == 0 || payload == nil {
		return
	}
	choices, _ := payload["choices"].([]any)
	for _, rawChoice := range choices {
		choice, _ := rawChoice.(map[string]any)
		for _, containerKey := range []string{"delta", "message"} {
			container, _ := choice[containerKey].(map[string]any)
			calls, _ := container["tool_calls"].([]any)
			for _, rawCall := range calls {
				call, _ := rawCall.(map[string]any)
				function, _ := call["function"].(map[string]any)
				name, _ := function["name"].(string)
				if name != "" {
					function["name"] = translate.RestoreToolCallName(name, names)
				}
			}
		}
	}
}

// closeOpenAIStreamDone writes the OpenAI terminal frame and flushes when
// possible. Used after structured mid-stream / heartbeat-committed errors so
// clients waiting on [DONE] do not hang on a dropped chunked body.
func closeOpenAIStreamDone(w http.ResponseWriter) {
	if w == nil {
		return
	}
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func writeStructuredStreamError(writer io.Writer, err error) error {
	if err == nil {
		return nil
	}
	classified := ClassifyAPIError(err)
	status := classified.Status
	if status == 0 {
		status = http.StatusBadGateway
	}
	code := firstNonEmpty(classified.Code, "upstream_error")
	typ := firstNonEmpty(classified.Type, "api_error")
	message := firstNonEmpty(classified.Message, code)
	errorPayload := map[string]any{
		"message":  message,
		"type":     typ,
		"code":     code,
		"kind":     firstNonEmpty(classified.Kind, accounts.KindUnavailable),
		"status":   status,
		"failover": classified.Failover,
	}
	if classified.RetryAfter > 0 {
		seconds := int(classified.RetryAfter / time.Second)
		if classified.RetryAfter%time.Second != 0 {
			seconds++
		}
		if seconds < 1 {
			seconds = 1
		}
		errorPayload["retry_after"] = seconds
	}
	payload, marshalErr := json.Marshal(map[string]any{"error": errorPayload})
	if marshalErr != nil {
		return marshalErr
	}
	if _, writeErr := io.WriteString(writer, "data: "+string(payload)+"\n\n"); writeErr != nil {
		return newStreamWriteError(writeErr)
	}
	return nil
}

func classifyStreamSSEError(eventName, data string) error {
	force := strings.EqualFold(strings.TrimSpace(eventName), "error")
	if !force && !streamJSONLooksLikeError(data) {
		return nil
	}
	status := streamErrorStatus(data)
	body := strings.TrimSpace(data)
	if inner := streamErrorBody(data); inner != "" {
		body = inner
	}
	return executor.ClassifyUpstreamBody(status, body)
}

func streamJSONLooksLikeError(raw string) bool {
	return stringPayloadLooksLikeError(strings.TrimSpace(raw))
}

// stringPayloadLooksLikeError is the allocation-free string twin of
// rawPayloadLooksLikeError for the per-frame relay hot path.
func stringPayloadLooksLikeError(raw string) bool {
	if raw == "" {
		return false
	}
	switch raw[0] {
	case '{':
		if !stringJSONMayLookLikeError(raw) {
			return false
		}
		var probe streamErrorProbe
		if json.Unmarshal([]byte(raw), &probe) != nil {
			return false
		}
		return probe.looksLikeError()
	case '"':
		var nested string
		if json.Unmarshal([]byte(raw), &nested) != nil {
			return false
		}
		return stringPayloadLooksLikeError(strings.TrimSpace(nested))
	}
	return false
}

// streamErrorProbe is the typed shape streamValueLooksLikeError inspects. Fast
// raw values keep the predicate on the hot relay path free of a map decode.
type streamErrorProbe struct {
	Choices json.RawMessage `json:"choices"`
	Error   json.RawMessage `json:"error"`
	Body    json.RawMessage `json:"body"`
	Status  *float64        `json:"status"`
	Code    json.RawMessage `json:"code"`
	MsgCode json.RawMessage `json:"msgCode"`
	Kind    json.RawMessage `json:"kind"`
	Message *string         `json:"message"`
}

func rawPayloadLooksLikeError(raw []byte) bool {
	return stringPayloadLooksLikeError(string(bytes.TrimSpace(raw)))
}

// stringJSONMayLookLikeError reports whether any top-level error key spelling
// appears in raw. A payload containing none of them cannot be an error frame,
// so content deltas skip the JSON decode. One pass over quote positions
// replaces seven bytes.Contains scans per frame; a false positive only costs
// one probe parse.
func stringJSONMayLookLikeError(raw string) bool {
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] != '"' {
			continue
		}
		rest := raw[i+1:]
		switch raw[i+1] {
		case 'e':
			if strings.HasPrefix(rest, `error"`) {
				return true
			}
		case 'b':
			if strings.HasPrefix(rest, `body"`) {
				return true
			}
		case 's':
			if strings.HasPrefix(rest, `status"`) {
				return true
			}
		case 'c':
			if strings.HasPrefix(rest, `code"`) {
				return true
			}
		case 'k':
			if strings.HasPrefix(rest, `kind"`) {
				return true
			}
		case 'm':
			if strings.HasPrefix(rest, `message"`) || strings.HasPrefix(rest, `msgCode"`) {
				return true
			}
		}
	}
	return false
}

func streamRawValuePresent(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return false
	}
	if raw[0] == '"' {
		var value string
		return json.Unmarshal(raw, &value) == nil && strings.TrimSpace(value) != ""
	}
	return true
}

func (p streamErrorProbe) looksLikeError() bool {
	hasChoices := p.Choices != nil
	if streamRawValuePresent(p.Error) {
		return true
	}
	if streamRawValuePresent(p.Body) && rawPayloadLooksLikeError(p.Body) {
		return true
	}
	if p.Status != nil && *p.Status >= 400 {
		return true
	}
	if streamRawValuePresent(p.Code) || streamRawValuePresent(p.MsgCode) || streamRawValuePresent(p.Kind) {
		return true
	}
	if !hasChoices && p.Message != nil && strings.TrimSpace(*p.Message) != "" {
		return true
	}
	return false
}

func streamErrorBody(raw string) string {
	var value any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &value) != nil {
		return ""
	}
	for {
		switch current := value.(type) {
		case string:
			var nested any
			if json.Unmarshal([]byte(strings.TrimSpace(current)), &nested) != nil {
				return current
			}
			value = nested
		case map[string]any:
			nested, ok := current["body"]
			if !ok {
				encoded, err := json.Marshal(current)
				if err != nil {
					return raw
				}
				return string(encoded)
			}
			value = nested
		default:
			return raw
		}
	}
}

func streamErrorStatus(raw string) int {
	var value any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &value) != nil {
		return 0
	}
	for {
		switch current := value.(type) {
		case map[string]any:
			for _, key := range []string{"status", "statusCode", "statusCodeValue"} {
				if status, ok := current[key].(float64); ok && int(status) >= 400 {
					return int(status)
				}
			}
			if nested, ok := current["body"]; ok {
				value = nested
				continue
			}
			if nested, ok := current["error"]; ok {
				value = nested
				continue
			}
			return 0
		case string:
			var nested any
			if json.Unmarshal([]byte(strings.TrimSpace(current)), &nested) != nil {
				return 0
			}
			value = nested
		default:
			return 0
		}
	}
}
