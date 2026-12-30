package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func (h *Handler) observeCompatibilityStreamFailure(r *http.Request, execution Execution, upstream executor.StreamResult, relayErr error) {
	if r.Context().Err() == nil && !errors.Is(relayErr, context.Canceled) && !errors.Is(relayErr, context.DeadlineExceeded) && !IsStreamClientDisconnect(relayErr) {
		h.Executor.ObserveStreamFailure(r.Context(), execution.Request, firstNonEmpty(upstream.PoolAccountID, upstream.AccountID), relayErr, firstNonEmpty(upstream.AttemptedModel, execution.Request.Model))
	}
}

func setCompatibilityStreamHeaders(w http.ResponseWriter, accountID, provider string) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	if accountID != "" {
		w.Header().Set("X-Qoder-Account", accountID)
		w.Header().Set("X-CLI2API-Account", accountID)
	}
	if provider != "" {
		w.Header().Set("X-CLI2API-Provider", provider)
	}
}

func compatibilityStreamWriter(w http.ResponseWriter) io.Writer {
	if flusher, ok := w.(http.Flusher); ok {
		return StreamFlushWriter{W: w, F: flusher}
	}
	return w
}

// relayAnthropicClientStream picks the single-hop path for /v1/messages.
// Anthropic upstream SSE is relayed natively; OpenAI chat deltas convert once
// via RelayAnthropicStream. Never collect into ChatOutcome then rebuild.
func relayAnthropicClientStream(writer io.Writer, body io.Reader, requestID, model string, toolNames map[string]string, nativeAnthropic bool, streamFormat, usageSource string) (StreamRelayStats, error) {
	hop := translate.SelectStreamHop(translate.ClientProtocolAnthropic, translate.ParseStreamFormat(streamFormat))
	if nativeAnthropic || hop == translate.StreamHopPassthrough {
		return relayNativeAnthropicStream(writer, body, toolNames)
	}
	// Primary single-hop: OpenAI chat SSE → Anthropic Messages SSE.
	return relayAnthropicStreamWithToolNamesAndSource(writer, body, requestID, model, toolNames, usageSource)
}

// relayOpenAIClientStream picks the single-hop path for /v1/chat/completions.
// Anthropic upstream SSE converts once via translate.AnthropicSSEToOpenAIChat;
// OpenAI chat deltas relay with tool-name restore. Never rebuild from ChatOutcome.
func relayOpenAIClientStream(w http.ResponseWriter, upstream executor.StreamResult, model string, toolNames map[string]string) (StreamRelayStats, error) {
	body := upstream.Response.Body
	hop := translate.SelectStreamHop(translate.ClientProtocolChat, translate.ParseStreamFormat(upstream.StreamFormat))
	switch hop {
	case translate.StreamHopAnthropicToOpenAI:
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			if err := translate.AnthropicSSEToOpenAIChat(pw, body, model); err != nil {
				_ = pw.CloseWithError(err)
			}
		}()
		defer pr.Close()
		return relayOpenAIStreamWithUsageSource(w, pr, toolNames, upstream.UsageSource)
	case translate.StreamHopResponsesToOpenAI:
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			if err := translate.ResponsesSSEToOpenAIChat(pw, body, model); err != nil {
				_ = pw.CloseWithError(err)
			}
		}()
		defer pr.Close()
		return relayOpenAIStreamWithUsageSource(w, pr, toolNames, upstream.UsageSource)
	default:
		return relayOpenAIStreamWithUsageSource(w, body, toolNames, upstream.UsageSource)
	}
}

// relayNativeAnthropicStream copies an upstream Anthropic SSE stream without
// translating it back to chat-completions. It only restores request-local tool
// names in content_block_start events; every other member and block type stays
// byte-for-byte what the provider sent. The stream is scanned rather than
// copied blindly so request logs still see message_stop, first-token timing,
// token usage (including cache_read_input_tokens / cache_creation_input_tokens)
// and byte counts.
//
// Decode/remarsal runs only when a sanitized tool name appears in the frame
// (same gate as RelayNativeResponsesStream). Usage and stop frames are parsed
// with a tiny struct so content deltas never pay a full json.Unmarshal.
func relayNativeAnthropicStream(dst io.Writer, src io.Reader, names map[string]string) (StreamRelayStats, error) {
	stats := StreamRelayStats{}
	scanBuf := stream.AcquireScanBuf()
	defer stream.ReleaseScanBuf(scanBuf)
	scanner := bufio.NewScanner(src)
	scanner.Buffer(*scanBuf, maxSSELineSize)
	var frameErr error
	frame := make([]string, 0, 4)
	var out []byte
	flushFrame := func() error {
		if len(frame) == 0 {
			if _, err := dst.Write([]byte{'\n'}); err != nil {
				return newStreamWriteError(err)
			}
			return nil
		}
		eventName, payload := nativeAnthropicFrame(frame)
		rewritten := ""
		if payload != "" && payload != "[DONE]" {
			stats.SSEEventCount++
			if anthropicFrameLooksLikeError(eventName, payload) {
				stats.FinishReason = "error"
				if classified := classifyStreamSSEError(eventName, payload); classified != nil {
					frameErr = classified
				} else {
					frameErr = executor.ClassifyUpstreamBody(0, payload)
				}
			} else {
				if stats.FirstTokenAt == nil && strings.Contains(payload, "content_block_delta") {
					now := time.Now()
					stats.FirstTokenAt = &now
				}
				if anthropicFrameNeedsObservation(payload) {
					observeAnthropicStreamFrame(payload, &stats)
				}
				if len(names) > 0 && frameMentionsChatToolName(payload, names) {
					var event map[string]any
					if json.Unmarshal([]byte(payload), &event) == nil && restoreAnthropicEventNames(event, names) {
						if encoded, err := json.Marshal(event); err == nil {
							rewritten = string(encoded)
						}
					}
				}
			}
		}

		out = out[:0]
		if rewritten == "" {
			for _, line := range frame {
				out = append(out, line...)
				out = append(out, '\n')
			}
		} else {
			for _, line := range frame {
				if strings.HasPrefix(line, "data:") {
					continue
				}
				out = append(out, line...)
				out = append(out, '\n')
			}
			out = append(out, "data: "...)
			out = append(out, rewritten...)
			out = append(out, '\n')
		}
		out = append(out, '\n')
		if _, err := dst.Write(out); err != nil {
			return newStreamWriteError(err)
		}
		frame = frame[:0]
		if frameErr != nil {
			return frameErr
		}
		return nil
	}
	for scanner.Scan() {
		raw := scanner.Bytes()
		if n := len(raw); n > 0 && raw[n-1] == '\r' {
			raw = raw[:n-1]
		}
		stats.BytesRead += int64(len(raw) + 1)
		if len(raw) == 0 {
			if err := flushFrame(); err != nil {
				return stats, err
			}
			continue
		}
		frame = append(frame, string(raw))
	}
	if err := scanner.Err(); err != nil {
		return stats, executor.StreamReadError(err)
	}
	if len(frame) > 0 {
		if err := flushFrame(); err != nil {
			return stats, err
		}
	}
	if !stats.SawDone {
		return stats, executor.StreamIncompleteError()
	}
	return stats, nil
}

// nativeAnthropicFrame preserves the hot-path zero-allocation behavior for the
// common one-data-line event while joining standards-compliant multi-line data.
func nativeAnthropicFrame(frame []string) (eventName, payload string) {
	eventName = "message"
	dataLines := 0
	for _, rawLine := range frame {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, "event:") {
			if name := strings.TrimSpace(strings.TrimPrefix(line, "event:")); name != "" {
				eventName = name
			}
			continue
		}
		if strings.HasPrefix(line, "data:") || line == "data" {
			dataLines++
			if dataLines == 1 {
				if line == "data" {
					payload = ""
				} else {
					payload = strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
				}
			}
		}
	}
	if dataLines <= 1 {
		return eventName, payload
	}
	joined := make([]string, 0, dataLines)
	for _, rawLine := range frame {
		line := strings.TrimSuffix(rawLine, "\r")
		if strings.HasPrefix(line, "data:") {
			joined = append(joined, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		} else if line == "data" {
			joined = append(joined, "")
		}
	}
	return eventName, strings.Join(joined, "\n")
}

// anthropicFrameLooksLikeError is a cheap gate for native Anthropic error
// frames. Most content deltas never allocate or unmarshal; only an explicit
// event: error or a JSON object whose type is error enters classification.
func anthropicFrameLooksLikeError(eventName, payload string) bool {
	if strings.EqualFold(strings.TrimSpace(eventName), "error") {
		return true
	}
	trimmed := strings.TrimSpace(payload)
	if !strings.HasPrefix(trimmed, "{") || !strings.Contains(trimmed, `"error"`) {
		return false
	}
	var frame struct {
		Type string `json:"type"`
	}
	return json.Unmarshal([]byte(trimmed), &frame) == nil && strings.EqualFold(strings.TrimSpace(frame.Type), "error")
}

type anthropicSSEUsage struct {
	InputTokens              int  `json:"input_tokens"`
	OutputTokens             int  `json:"output_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
}

// anthropicFrameNeedsObservation gates JSON parsing to the only three frame
// types that carry accounting facts; content deltas stay zero-copy.
func anthropicFrameNeedsObservation(payload string) bool {
	return strings.Contains(payload, "message_start") ||
		strings.Contains(payload, "message_delta") ||
		strings.Contains(payload, "message_stop")
}

func observeAnthropicStreamFrame(payload string, stats *StreamRelayStats) {
	var frame struct {
		Type    string `json:"type"`
		Message struct {
			Usage *anthropicSSEUsage `json:"usage"`
		} `json:"message"`
		Usage *anthropicSSEUsage `json:"usage"`
		Delta struct {
			StopReason string `json:"stop_reason"`
		} `json:"delta"`
	}
	if json.Unmarshal([]byte(payload), &frame) != nil {
		return
	}
	switch frame.Type {
	case "message_start":
		if frame.Message.Usage != nil {
			applyAnthropicSSEUsage(stats, *frame.Message.Usage)
		}
	case "message_delta":
		if frame.Usage != nil {
			applyAnthropicSSEUsage(stats, *frame.Usage)
		}
		if frame.Delta.StopReason != "" {
			stats.FinishReason = frame.Delta.StopReason
		}
	case "message_stop":
		stats.SawDone = true
	}
}

// applyAnthropicSSEUsage converts Anthropic's split usage fields into the
// gateway's OpenAI-style totals (prompt includes cached tokens, mirroring
// anthropicUsage's inverse). Counts on message_delta are cumulative totals, so
// last-write-wins is correct.
func applyAnthropicSSEUsage(stats *StreamRelayStats, usage anthropicSSEUsage) {
	if usage.CacheReadInputTokens != nil {
		value := *usage.CacheReadInputTokens
		stats.CacheReadTokens = &value
		stats.CachedTokens = &value
	}
	if usage.CacheCreationInputTokens != nil {
		value := *usage.CacheCreationInputTokens
		stats.CacheWriteTokens = &value
	}
	if usage.InputTokens > 0 || usage.CacheReadInputTokens != nil || usage.CacheCreationInputTokens != nil {
		stats.PromptTokens = ptrInt(usage.InputTokens + derefInt(stats.CacheReadTokens) + derefInt(stats.CacheWriteTokens))
	}
	if usage.OutputTokens > 0 {
		stats.CompletionTokens = ptrInt(usage.OutputTokens)
	}
	stats.UsageSource = "upstream"
}

// frameMentionsChatToolName is the cheap gate before unmarshaling an Anthropic
// SSE data payload for tool-name restore (mirrors native Responses).
func frameMentionsChatToolName(data string, names map[string]string) bool {
	for safe := range names {
		if safe != "" && strings.Contains(data, safe) {
			return true
		}
	}
	return false
}

// restoreAnthropicEventNames rewrites nested "name" fields. It returns whether
// any value changed so callers can skip remarsal on no-op frames.
func restoreAnthropicEventNames(value any, names map[string]string) bool {
	changed := false
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if key == "name" {
				if text, ok := child.(string); ok {
					if restored := translate.RestoreToolCallName(text, names); restored != text {
						typed[key] = restored
						changed = true
					}
					continue
				}
			}
			if restoreAnthropicEventNames(child, names) {
				changed = true
			}
		}
	case []any:
		for _, child := range typed {
			if restoreAnthropicEventNames(child, names) {
				changed = true
			}
		}
	}
	return changed
}

func streamRequestStatus(err error) string {
	if err == nil {
		return accounts.RequestStatusOK
	}
	if IsStreamClientDisconnect(err) {
		return accounts.RequestStatusCanceled
	}
	return accounts.RequestStatusError
}

// streamLogStatus records a completed upstream stream as success even when the
// caller closes the connection after the terminal frame. A disconnect before
// that frame stays canceled; anything else stays an error.
func streamLogStatus(err error, completed bool, clientGone bool) string {
	status := streamRequestStatus(err)
	if err == nil {
		return status
	}
	disconnected := clientGone || IsStreamClientDisconnect(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	if !disconnected {
		return accounts.RequestStatusError
	}
	if completed {
		return accounts.RequestStatusOK
	}
	return accounts.RequestStatusCanceled
}

func streamTTFB(started time.Time, fallback int, stats StreamRelayStats) int {
	if stats.FirstTokenAt == nil {
		return fallback
	}
	ttfb := int(stats.FirstTokenAt.Sub(started).Milliseconds())
	if ttfb < 1 {
		return 1
	}
	return ttfb
}

// sseEventBufPool reuses the frame buffer writeSSEEvent assembles, so a relay
// does not allocate a fresh scratch slice per event.
const sseEventBufRetain = 32 << 10

var sseEventBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 0, 512)
		return &buf
	},
}

const hexDigits = "0123456789abcdef"

// appendJSONStringEscaped appends s as the body of a JSON string literal
// (without the surrounding quotes), matching encoding/json's default escaping
// including HTML-safe characters and the U+2028/U+2029 line separators.
func appendJSONStringEscaped(dst []byte, s string) []byte {
	for i := 0; i < len(s); {
		c := s[i]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && size == 1 {
				dst = append(dst, `\ufffd`...)
				i++
				continue
			}
			if r == '\u2028' || r == '\u2029' {
				dst = append(dst, `\u202`...)
				dst = append(dst, hexDigits[r&0xF])
				i += size
				continue
			}
			dst = append(dst, s[i:i+size]...)
			i += size
			continue
		}
		switch c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		case '<', '>', '&':
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xF])
		default:
			if c < 0x20 {
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xF])
			} else {
				dst = append(dst, c)
			}
		}
		i++
	}
	return dst
}

// writeAnthropicDeltaEvent writes a content_block_delta frame straight into a
// pooled buffer instead of building a struct and running json.Marshal on every
// token chunk. field is "text" or "thinking".
func writeAnthropicDeltaEvent(writer io.Writer, index int, deltaType, field, value string) error {
	slot := sseEventBufPool.Get().(*[]byte)
	buf := (*slot)[:0]
	buf = append(buf, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":"...)
	buf = strconv.AppendInt(buf, int64(index), 10)
	buf = append(buf, ",\"delta\":{\"type\":\""...)
	buf = append(buf, deltaType...)
	buf = append(buf, "\",\""...)
	buf = append(buf, field...)
	buf = append(buf, "\":\""...)
	buf = appendJSONStringEscaped(buf, value)
	buf = append(buf, "\"}}\n\n"...)
	_, writeErr := writer.Write(buf)
	if cap(buf) <= sseEventBufRetain {
		*slot = buf[:0]
		sseEventBufPool.Put(slot)
	}
	if writeErr != nil {
		return newStreamWriteError(writeErr)
	}
	return nil
}

func writeSSEEvent(writer io.Writer, event string, payload any) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	slot := sseEventBufPool.Get().(*[]byte)
	buf := (*slot)[:0]
	if event != "" {
		buf = append(buf, "event: "...)
		buf = append(buf, event...)
		buf = append(buf, '\n')
	}
	buf = append(buf, "data: "...)
	buf = append(buf, encoded...)
	buf = append(buf, '\n', '\n')
	_, writeErr := writer.Write(buf)
	if cap(buf) <= sseEventBufRetain {
		*slot = buf[:0]
		sseEventBufPool.Put(slot)
	}
	if writeErr != nil {
		return newStreamWriteError(writeErr)
	}
	return nil
}

func writeAnthropicStreamError(writer io.Writer, err error) error {
	classified := ClassifyAPIError(err)
	if err := writeSSEEvent(writer, "error", map[string]any{"type": "error", "error": map[string]string{"type": anthropicErrorType(classified.Kind), "message": classified.Message}}); err != nil {
		return err
	}
	// Clients and proxies that treat message_stop as the stream end hang if we
	// only emit the error event after an early-commit heartbeat or mid-relay
	// failure (mirrors OpenAI's error + [DONE] close).
	if err := writeSSEEvent(writer, "message_stop", map[string]string{"type": "message_stop"}); err != nil {
		return err
	}
	flushStreamWriter(writer)
	return nil
}

func writeResponsesStreamError(writer io.Writer, err error) error {
	classified := ClassifyAPIError(err)
	if err := writeSSEEvent(writer, "error", map[string]any{"type": "error", "error": map[string]any{"type": classified.Type, "code": classified.Code, "message": classified.Message}}); err != nil {
		return err
	}
	// Responses streams terminate on response.failed / completed / incomplete.
	// Without response.failed after a committed error, clients wait forever.
	code := firstNonEmpty(classified.Code, "upstream_error")
	message := firstNonEmpty(classified.Message, code)
	if err := writeSSEEvent(writer, "response.failed", map[string]any{
		"type": "response.failed",
		"response": map[string]any{
			"status": "failed",
			"error": map[string]any{
				"code":    code,
				"message": message,
			},
		},
	}); err != nil {
		return err
	}
	flushStreamWriter(writer)
	return nil
}

func flushStreamWriter(writer io.Writer) {
	if flusher, ok := writer.(http.Flusher); ok {
		flusher.Flush()
	}
}

// openAIToolCallDelta is one streamed tool_call fragment. Arguments stays raw
// so a partial JSON string is never re-encoded on the way to the accumulator.
type openAIToolCallDelta struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

// openAIDeltaFrame is the decoded OpenAI chat SSE chunk shared by the
// accumulator and both streaming converters, so each frame is decoded once
// instead of once per consumer.
type openAIDeltaFrame struct {
	Choices []openAIStreamChoice `json:"choices"`
}

type openAIStreamChoice struct {
	FinishReason string `json:"finish_reason"`
	Delta        struct {
		Content          string                `json:"content"`
		ReasoningContent string                `json:"reasoning_content"`
		Refusal          string                `json:"refusal"`
		ToolCalls        []openAIToolCallDelta `json:"tool_calls"`
	} `json:"delta"`
}

type streamedChatOutput struct {
	content      strings.Builder
	reasoning    strings.Builder
	refusal      strings.Builder
	toolCalls    map[int]*proxyToolCall
	finishReason string
	// textBytes counts content bytes for first-token detection even when the
	// converter does not need the text itself.
	textBytes int
	// collectText keeps the accumulated content/reasoning. Only the Responses
	// converter needs the full text (it becomes output_text.done); the
	// Anthropic converter emits every delta as it arrives, so retaining a
	// megabyte-long completion there was pure waste.
	collectText bool
	// resolved maps a chunk's tool_call position to the call index it belongs
	// to, so converters can reuse the same grouping the accumulator chose.
	resolved []int
}

func (o *streamedChatOutput) apply(chunk *openAIDeltaFrame) bool {
	if chunk == nil {
		return false
	}
	sawOutput := false
	o.resolved = o.resolved[:0]
	lastIndex := -1
	for _, choice := range chunk.Choices {
		if choice.FinishReason != "" {
			o.finishReason = choice.FinishReason
		}
		if choice.Delta.Content != "" {
			sawOutput = true
			o.textBytes += len(choice.Delta.Content)
			if o.collectText {
				o.content.WriteString(choice.Delta.Content)
			}
		}
		if choice.Delta.ReasoningContent != "" {
			sawOutput = true
			if o.collectText {
				o.reasoning.WriteString(choice.Delta.ReasoningContent)
			}
		}
		if choice.Delta.Refusal != "" {
			sawOutput = true
			o.textBytes += len(choice.Delta.Refusal)
			if o.collectText {
				o.refusal.WriteString(choice.Delta.Refusal)
			}
		}
		for callPosition, delta := range choice.Delta.ToolCalls {
			if o.toolCalls == nil {
				o.toolCalls = map[int]*proxyToolCall{}
			}
			index := o.resolveToolCallIndex(delta.Index, delta.ID, delta.Function.Name, callPosition, lastIndex)
			lastIndex = index
			call := o.toolCalls[index]
			if call == nil {
				call = &proxyToolCall{}
				o.toolCalls[index] = call
			}
			if delta.ID != "" {
				call.ID = delta.ID
			}
			if delta.Function.Name != "" {
				call.Name = mergeToolName(call.Name, delta.Function.Name)
			}
			fragment := argumentFragment(delta.Function.Arguments)
			call.Arguments = mergeToolArguments(call.Arguments, fragment)
			sawOutput = sawOutput || delta.ID != "" || delta.Function.Name != "" || fragment != ""
			o.resolved = append(o.resolved, index)
		}
	}
	return sawOutput
}

// resolveToolCallIndex keeps fragments with one call together. Upstreams that
// omit `index` either keep streaming the same call (no id/name, fold into
// the previous one) or start a new call (id or name present, next slot).
func (o *streamedChatOutput) resolveToolCallIndex(declared *int, id, name string, position, lastIndex int) int {
	startsCall := id != "" || name != ""
	switch {
	case declared != nil && !startsCall:
		return *declared
	case declared != nil && startsCall:
		if o.callIsDifferent(*declared, id, name) {
			return maxToolCallIndex(o.toolCalls) + 1
		}
		return *declared
	case startsCall:
		if position == 0 && !o.callIsDifferent(0, id, name) {
			return 0
		}
		return maxToolCallIndex(o.toolCalls) + 1
	case lastIndex >= 0:
		return lastIndex
	default:
		return position
	}
}

// callIsDifferent reports whether this delta starts a new call on an index
// that already holds one. Two calls of the same tool are common, so the
// call id is what separates them; a name-only comparison would merge them.
func (o *streamedChatOutput) callIsDifferent(index int, id, name string) bool {
	existing := o.toolCalls[index]
	if existing == nil || (existing.Name == "" && existing.ID == "") {
		return false
	}
	if id != "" && existing.ID != "" {
		return existing.ID != id
	}
	return name != "" && existing.Name != "" && existing.Name != name
}

func maxToolCallIndex(calls map[int]*proxyToolCall) int {
	maximum := -1
	for index := range calls {
		if index > maximum {
			maximum = index
		}
	}
	return maximum
}

// argumentFragment normalizes the arguments field of a stream delta. Some
// upstreams send a JSON object where the OpenAI schema expects a string; a
// strict `string` decode would drop the whole chunk, content included.
func argumentFragment(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var value any
	if json.Unmarshal(raw, &value) == nil {
		if encoded, err := json.Marshal(value); err == nil {
			return string(encoded)
		}
	}
	return ""
}

// mergeToolArguments appends a delta fragment, but tolerates upstreams that
// resend the whole argument buffer (or its tail) on every chunk — concatenating
// those blindly is what produces `{"a":1}{"a":1}` and an invalid tool call.
func mergeToolArguments(base, fragment string) string {
	if fragment == "" {
		return base
	}
	if base == "" {
		return fragment
	}
	if len(fragment) > len(base) && strings.HasPrefix(fragment, base) {
		return fragment
	}
	if len(fragment) >= 8 && strings.HasSuffix(base, fragment) {
		return base
	}
	return base + fragment
}

// mergeToolName joins incremental name deltas while accepting providers that
// repeat the accumulated name in a later chunk.
func mergeToolName(base, fragment string) string {
	if fragment == "" {
		return base
	}
	if base == "" {
		return fragment
	}
	if fragment == base || strings.HasSuffix(base, fragment) {
		return base
	}
	if strings.HasPrefix(fragment, base) {
		return fragment
	}
	return base + fragment
}

func (o *streamedChatOutput) calls() []proxyToolCall {
	indexes := make([]int, 0, len(o.toolCalls))
	for index := range o.toolCalls {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	calls := make([]proxyToolCall, 0, len(indexes))
	for _, index := range indexes {
		call := o.toolCalls[index]
		if call == nil || call.Name == "" {
			continue
		}
		calls = append(calls, *call)
	}
	return calls
}

// hasIncompleteTools mirrors openAIToolNormalizer for translated streams.
func (o *streamedChatOutput) hasIncompleteTools() bool {
	named := 0
	unfinished := false
	for _, call := range o.toolCalls {
		if call == nil {
			continue
		}
		if call.Name == "" {
			if strings.TrimSpace(call.Arguments) != "" || call.ID != "" {
				return true
			}
			continue
		}
		named++
		if translate.ToolArgumentsUnfinished(call.Arguments) {
			unfinished = true
		}
	}
	switch o.finishReason {
	case "tool_calls", "function_call":
		if named == 0 {
			return true
		}
	}
	return unfinished
}

func consumeOpenAIStream(body io.Reader, handle func(*openAIDeltaFrame, *streamedChatOutput) error, collectText bool, defaultUsageSource string) (stats StreamRelayStats, output streamedChatOutput, err error) {
	output = streamedChatOutput{collectText: collectText}
	countedBody := &countingReader{Reader: body}
	defer func() { stats.BytesRead = countedBody.Bytes() }()
	scanBuf := stream.AcquireScanBuf()
	defer stream.ReleaseScanBuf(scanBuf)
	scanner := bufio.NewScanner(countedBody)
	scanner.Buffer(*scanBuf, maxSSELineSize)
	var frame []string
	var textPrefix stream.EmptyThinkingPrefix
	reasoningStarted := false
	consumeChunk := func(chunk *openAIDeltaFrame) error {
		for i := range chunk.Choices {
			choice := &chunk.Choices[i]
			delta := &choice.Delta
			delta.Content = textPrefix.WriteText(delta.Content)
			if choice.FinishReason != "" || len(delta.ToolCalls) > 0 {
				delta.Content += textPrefix.Finish()
			}
			if strings.TrimSpace(delta.ReasoningContent) != "" {
				reasoningStarted = true
			} else if !reasoningStarted {
				delta.ReasoningContent = ""
			}
			if delta.Content != "" || len(delta.ToolCalls) > 0 {
				reasoningStarted = false
			}
		}
		beforeContent := output.textBytes
		beforeFinish := output.finishReason
		sawOutput := output.apply(chunk)
		stats.FinishReason = output.finishReason
		stats.SawOutput = stats.SawOutput || sawOutput
		if stats.SawUpstreamDone && output.finishReason != beforeFinish {
			stats.DoneBeforeFinish = true
		}
		if stats.FirstTokenAt == nil && output.textBytes > beforeContent {
			now := time.Now()
			stats.FirstTokenAt = &now
		}
		return handle(chunk, &output)
	}
	flushText := func() error {
		if pending := textPrefix.Finish(); pending != "" {
			var choice openAIStreamChoice
			choice.Delta.Content = pending
			return consumeChunk(&openAIDeltaFrame{Choices: []openAIStreamChoice{choice}})
		}
		return nil
	}
	flush := func() error {
		if len(frame) == 0 {
			return nil
		}
		eventName, data := parseSSEFrame(frame)
		frame = frame[:0]
		stats.SSEEventCount++
		payloadText := strings.TrimSpace(data)
		if eventName != "message" || payloadText != "" {
			stats.LastEvent = eventName
		}
		if classified := classifyStreamSSEError(eventName, data); classified != nil {
			return classified
		}
		if payloadText == "[DONE]" && !stats.SawUpstreamDone {
			if err := flushText(); err != nil {
				return err
			}
			stats.SawUpstreamDone = true
			return nil
		}
		payload := json.RawMessage(payloadText)
		// json.Unmarshal validates the payload itself; a separate json.Valid
		// pass would walk every frame twice.
		if stream.PayloadMayCarryUsage(payload) {
			if usage, ok := parseStreamUsagePayloadWithSource(payload, defaultUsageSource); ok {
				usage.FirstTokenAt = stats.FirstTokenAt
				usage.SawDone = stats.SawDone
				stats.MergeUsage(usage)
				stats.FirstTokenAt = usage.FirstTokenAt
				stats.SawDone = usage.SawDone
			}
		}
		var chunk openAIDeltaFrame
		if json.Unmarshal(payload, &chunk) != nil {
			return nil
		}
		return consumeChunk(&chunk)
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				return stats, output, err
			}
			if stats.SawUpstreamDone && output.finishReason != "" {
				break
			}
			continue
		}
		frame = append(frame, line)
	}
	if err := scanner.Err(); err != nil {
		return stats, output, executor.StreamReadError(err)
	}
	if err := flush(); err != nil {
		return stats, output, err
	}
	if err := flushText(); err != nil {
		return stats, output, err
	}
	if output.hasIncompleteTools() || stats.DoneBeforeFinish || (!stats.SawUpstreamDone && output.finishReason == "") {
		return stats, output, executor.StreamIncompleteError()
	}
	stats.SawDone = true
	return stats, output, nil
}

// RelayAnthropicStream is the primary single-hop OpenAI chat SSE → Anthropic
// Messages SSE converter. Prefer this over collecting ChatOutcome then
// rebuilding Anthropic events.
func RelayAnthropicStream(writer io.Writer, body io.Reader, requestID, model string) (StreamRelayStats, error) {
	return RelayAnthropicStreamWithToolNames(writer, body, requestID, model, nil)
}

func RelayAnthropicStreamWithToolNames(writer io.Writer, body io.Reader, requestID, model string, toolNames map[string]string) (StreamRelayStats, error) {
	return relayAnthropicStreamWithToolNamesAndSource(writer, body, requestID, model, toolNames, "")
}

func relayAnthropicStreamWithToolNamesAndSource(writer io.Writer, body io.Reader, requestID, model string, toolNames map[string]string, defaultUsageSource string) (StreamRelayStats, error) {
	messageID := "msg_" + requestID
	if err := writeSSEEvent(writer, "message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": messageID, "type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]int{"input_tokens": 0, "output_tokens": 0},
	}}); err != nil {
		return StreamRelayStats{}, err
	}
	textStarted := false
	textBlockIndex := -1
	thinkingStarted := false
	thinkingBlockIndex := -1
	toolBlocks := map[int]int{}
	pendingToolNames := map[int]string{}
	nextBlock := 0
	closeThinking := func() error {
		if !thinkingStarted {
			return nil
		}
		if err := writeSSEEvent(writer, "content_block_stop", map[string]any{"type": "content_block_stop", "index": thinkingBlockIndex}); err != nil {
			return err
		}
		thinkingStarted = false
		return nil
	}
	closeText := func() error {
		if !textStarted {
			return nil
		}
		if err := writeSSEEvent(writer, "content_block_stop", map[string]any{"type": "content_block_stop", "index": textBlockIndex}); err != nil {
			return err
		}
		textStarted = false
		return nil
	}
	startToolBlock := func(index int, call *proxyToolCall) error {
		if _, exists := toolBlocks[index]; exists {
			return nil
		}
		if call == nil || call.Name == "" {
			return nil
		}
		if err := closeThinking(); err != nil {
			return err
		}
		if err := closeText(); err != nil {
			return err
		}
		blockIndex := nextBlock
		nextBlock++
		toolBlocks[index] = blockIndex
		if call.ID == "" {
			call.ID = fmt.Sprintf("toolu_%s_%d", requestID, index)
		}
		return writeSSEEvent(writer, "content_block_start", map[string]any{"type": "content_block_start", "index": blockIndex, "content_block": map[string]any{"type": "tool_use", "id": call.ID, "name": translate.RestoreToolCallName(call.Name, toolNames), "input": map[string]any{}}})
	}
	stats, output, err := consumeOpenAIStream(body, func(chunk *openAIDeltaFrame, current *streamedChatOutput) error {
		for _, choice := range chunk.Choices {
			if reasoning := choice.Delta.ReasoningContent; reasoning != "" {
				// Anthropic streams cannot keep a text block open while a
				// thinking block starts. Some OpenAI-compatible upstreams emit
				// late reasoning after text, so close the text block first.
				if textStarted {
					if err := closeText(); err != nil {
						return err
					}
				}
				if !thinkingStarted {
					thinkingBlockIndex = nextBlock
					nextBlock++
					if err := writeSSEEvent(writer, "content_block_start", map[string]any{"type": "content_block_start", "index": thinkingBlockIndex, "content_block": map[string]any{"type": "thinking", "thinking": ""}}); err != nil {
						return err
					}
					thinkingStarted = true
				}
				if err := writeAnthropicDeltaEvent(writer, thinkingBlockIndex, "thinking_delta", "thinking", reasoning); err != nil {
					return err
				}
			}
			if content := choice.Delta.Content; content != "" {
				if err := closeThinking(); err != nil {
					return err
				}
				if !textStarted {
					textBlockIndex = nextBlock
					nextBlock++
					if err := writeSSEEvent(writer, "content_block_start", map[string]any{"type": "content_block_start", "index": textBlockIndex, "content_block": map[string]any{"type": "text", "text": ""}}); err != nil {
						return err
					}
					textStarted = true
				}
				if err := writeAnthropicDeltaEvent(writer, textBlockIndex, "text_delta", "text", content); err != nil {
					return err
				}
			}
			if refusal := choice.Delta.Refusal; refusal != "" {
				if err := closeThinking(); err != nil {
					return err
				}
				if !textStarted {
					textBlockIndex = nextBlock
					nextBlock++
					if err := writeSSEEvent(writer, "content_block_start", map[string]any{"type": "content_block_start", "index": textBlockIndex, "content_block": map[string]any{"type": "text", "text": ""}}); err != nil {
						return err
					}
					textStarted = true
				}
				if err := writeAnthropicDeltaEvent(writer, textBlockIndex, "text_delta", "text", refusal); err != nil {
					return err
				}
			}
			for callPosition := range choice.Delta.ToolCalls {
				index, ok := resolvedCallIndex(current, callPosition)
				if !ok {
					continue
				}
				call := current.toolCalls[index]
				if call == nil || call.Name == "" {
					continue
				}
				previousName, pending := pendingToolNames[index]
				pendingToolNames[index] = call.Name
				if !pending || previousName != call.Name {
					if choice.FinishReason != "" {
						if err := startToolBlock(index, call); err != nil {
							return err
						}
					}
					continue
				}
				if err := startToolBlock(index, call); err != nil {
					return err
				}
			}
			if choice.FinishReason != "" {
				pendingIndexes := make([]int, 0, len(pendingToolNames))
				for index := range pendingToolNames {
					pendingIndexes = append(pendingIndexes, index)
				}
				sort.Ints(pendingIndexes)
				for _, index := range pendingIndexes {
					if err := startToolBlock(index, current.toolCalls[index]); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}, false, defaultUsageSource)
	if err != nil {
		return stats, err
	}
	stats.FinishReason = output.finishReason
	if err := closeThinking(); err != nil {
		return stats, err
	}
	if err := closeText(); err != nil {
		return stats, err
	}
	toolIndexes := make([]int, 0, len(output.toolCalls))
	for index := range output.toolCalls {
		toolIndexes = append(toolIndexes, index)
	}
	sort.Ints(toolIndexes)
	for _, index := range toolIndexes {
		call := output.toolCalls[index]
		if err := startToolBlock(index, call); err != nil {
			return stats, err
		}
	}
	// Arguments are held until the block closes so they can be normalized
	// first: a damaged buffer would otherwise reach the client as several
	// input_json_delta fragments that never parse.
	if err := writeToolArguments(writer, &output, toolBlocks, requestID, model); err != nil {
		return stats, err
	}
	for _, blockIndex := range sortedBlockIndexes(toolBlocks) {
		if err := writeSSEEvent(writer, "content_block_stop", map[string]any{"type": "content_block_stop", "index": blockIndex}); err != nil {
			return stats, err
		}
	}
	calls := output.calls()
	// message_start goes out before any usage is known, so the final counts,
	// input included, ride on message_delta.
	deltaUsage := anthropicUsage(derefInt(stats.PromptTokens), derefInt(stats.CompletionTokens), stats.CacheReadTokens, stats.CacheWriteTokens)
	if err := writeSSEEvent(writer, "message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": anthropicStopReason(output.finishReason, calls), "stop_sequence": nil}, "usage": deltaUsage}); err != nil {
		return stats, err
	}
	if err := writeSSEEvent(writer, "message_stop", map[string]string{"type": "message_stop"}); err != nil {
		return stats, err
	}
	stats.SawDone = true
	return stats, nil
}

type responsesEventWriter struct {
	writer         io.Writer
	sequenceNumber int
	toolNames      map[string]translate.ResponseToolName
}

func (w *responsesEventWriter) write(event string, payload any) error {
	translate.RestoreResponseToolNames(payload, w.toolNames)
	if object, ok := payload.(map[string]any); ok {
		object["sequence_number"] = w.sequenceNumber
		w.sequenceNumber++
	}
	return writeSSEEvent(w.writer, event, payload)
}

func RelayResponsesStream(writer io.Writer, body io.Reader, requestID, model string, names map[string]translate.ResponseToolName) (StreamRelayStats, error) {
	return relayResponsesStreamWithSource(writer, body, requestID, model, names, "")
}

func relayResponsesStreamWithSource(writer io.Writer, body io.Reader, requestID, model string, names map[string]translate.ResponseToolName, defaultUsageSource string) (StreamRelayStats, error) {
	eventWriter := responsesEventWriter{writer: writer, toolNames: names}
	responseID := "resp_" + requestID
	created := time.Now().Unix()
	inProgress := map[string]any{"id": responseID, "object": "response", "created_at": created, "status": "in_progress", "model": model, "output": []any{}}
	if err := eventWriter.write("response.created", map[string]any{"type": "response.created", "response": inProgress}); err != nil {
		return StreamRelayStats{}, err
	}
	textStarted := false
	messageStarted := false
	reasoningStarted := false
	refusalStarted := false
	reasoningID := "rs_" + requestID
	messageOutputIndex := -1
	messageContentIndex := 0
	textContentIndex := -1
	refusalContentIndex := -1
	reasoningText := strings.Builder{}
	refusalText := strings.Builder{}
	toolCallIDs := map[int]string{}
	nextOutputIndex := 0
	reasoningOutputIndex := -1
	textOutputIndex := -1
	closeReasoning := func() error {
		if !reasoningStarted {
			return nil
		}
		if err := eventWriter.write("response.reasoning_summary_text.done", map[string]any{"type": "response.reasoning_summary_text.done", "item_id": reasoningID, "output_index": reasoningOutputIndex, "summary_index": 0, "text": reasoningText.String()}); err != nil {
			return err
		}
		if err := eventWriter.write("response.reasoning_summary_part.done", map[string]any{"type": "response.reasoning_summary_part.done", "item_id": reasoningID, "output_index": reasoningOutputIndex, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": reasoningText.String()}}); err != nil {
			return err
		}
		if err := eventWriter.write("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": reasoningOutputIndex, "item": map[string]any{"id": reasoningID, "type": "reasoning", "status": "completed", "summary": []any{map[string]any{"type": "summary_text", "text": reasoningText.String()}}}}); err != nil {
			return err
		}
		reasoningStarted = false
		return nil
	}
	startMessage := func() error {
		if messageStarted {
			return nil
		}
		messageStarted = true
		messageOutputIndex = nextOutputIndex
		nextOutputIndex++
		return eventWriter.write("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": messageOutputIndex, "item": map[string]any{"id": "msg_" + requestID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}})
	}
	stats, output, err := consumeOpenAIStream(body, func(chunk *openAIDeltaFrame, current *streamedChatOutput) error {
		for _, choice := range chunk.Choices {
			if reasoning := choice.Delta.ReasoningContent; reasoning != "" {
				if !reasoningStarted {
					reasoningStarted = true
					reasoningOutputIndex = nextOutputIndex
					nextOutputIndex++
					if err := eventWriter.write("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": reasoningOutputIndex, "item": map[string]any{"id": reasoningID, "type": "reasoning", "status": "in_progress", "summary": []any{}}}); err != nil {
						return err
					}
					if err := eventWriter.write("response.reasoning_summary_part.added", map[string]any{"type": "response.reasoning_summary_part.added", "item_id": reasoningID, "output_index": reasoningOutputIndex, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": ""}}); err != nil {
						return err
					}
				}
				reasoningText.WriteString(reasoning)
				if err := eventWriter.write("response.reasoning_summary_text.delta", map[string]any{"type": "response.reasoning_summary_text.delta", "item_id": reasoningID, "output_index": reasoningOutputIndex, "summary_index": 0, "delta": reasoning}); err != nil {
					return err
				}
			}
			if content := choice.Delta.Content; content != "" {
				if err := closeReasoning(); err != nil {
					return err
				}
				if err := startMessage(); err != nil {
					return err
				}
				if !textStarted {
					textOutputIndex = messageOutputIndex
					textContentIndex = messageContentIndex
					messageContentIndex++
					if err := eventWriter.write("response.content_part.added", map[string]any{"type": "response.content_part.added", "item_id": "msg_" + requestID, "output_index": textOutputIndex, "content_index": textContentIndex, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}); err != nil {
						return err
					}
					textStarted = true
				}
				if err := eventWriter.write("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_" + requestID, "output_index": textOutputIndex, "content_index": textContentIndex, "delta": content}); err != nil {
					return err
				}
			}
			if refusal := choice.Delta.Refusal; refusal != "" {
				if err := closeReasoning(); err != nil {
					return err
				}
				if err := startMessage(); err != nil {
					return err
				}
				if !refusalStarted {
					refusalContentIndex = messageContentIndex
					messageContentIndex++
					if err := eventWriter.write("response.content_part.added", map[string]any{"type": "response.content_part.added", "item_id": "msg_" + requestID, "output_index": messageOutputIndex, "content_index": refusalContentIndex, "part": map[string]any{"type": "refusal", "refusal": ""}}); err != nil {
						return err
					}
					refusalStarted = true
				}
				refusalText.WriteString(refusal)
				if err := eventWriter.write("response.refusal.delta", map[string]any{"type": "response.refusal.delta", "item_id": "msg_" + requestID, "output_index": messageOutputIndex, "content_index": refusalContentIndex, "delta": refusal}); err != nil {
					return err
				}
			}
			for callPosition, delta := range choice.Delta.ToolCalls {
				index, ok := resolvedCallIndex(current, callPosition)
				if !ok {
					continue
				}
				if err := closeReasoning(); err != nil {
					return err
				}
				if delta.ID != "" {
					toolCallIDs[index] = delta.ID
				}
				if toolCallIDs[index] == "" {
					toolCallIDs[index] = fmt.Sprintf("call_%s_%d", requestID, index)
				}
				// Arguments are not streamed as deltas: a damaged buffer would
				// reach the client as fragments that never parse. The normalized
				// full string is delivered once in response.function_call_arguments.done.
			}
		}
		return nil
	}, true, defaultUsageSource)
	if err != nil {
		return stats, err
	}
	stats.FinishReason = output.finishReason
	if err := closeReasoning(); err != nil {
		return stats, err
	}
	content := output.content.String()
	refusal := output.refusal.String()
	calls := output.calls()
	if normalizeProxyToolCallArguments(calls) {
		log.Printf("tool call arguments normalized request_id=%q model=%q finish_reason=%q calls=%d", requestID, model, output.finishReason, len(calls))
	}
	messageContent := make([]any, 0, 2)
	if textStarted {
		if err := eventWriter.write("response.output_text.done", map[string]any{"type": "response.output_text.done", "item_id": "msg_" + requestID, "output_index": textOutputIndex, "content_index": textContentIndex, "text": content}); err != nil {
			return stats, err
		}
		if err := eventWriter.write("response.content_part.done", map[string]any{"type": "response.content_part.done", "item_id": "msg_" + requestID, "output_index": textOutputIndex, "content_index": textContentIndex, "part": map[string]any{"type": "output_text", "text": content, "annotations": []any{}}}); err != nil {
			return stats, err
		}
		messageContent = append(messageContent, map[string]any{"type": "output_text", "text": content, "annotations": []any{}})
	}
	if refusalStarted {
		if err := eventWriter.write("response.refusal.done", map[string]any{"type": "response.refusal.done", "item_id": "msg_" + requestID, "output_index": messageOutputIndex, "content_index": refusalContentIndex, "refusal": refusal}); err != nil {
			return stats, err
		}
		if err := eventWriter.write("response.content_part.done", map[string]any{"type": "response.content_part.done", "item_id": "msg_" + requestID, "output_index": messageOutputIndex, "content_index": refusalContentIndex, "part": map[string]any{"type": "refusal", "refusal": refusal}}); err != nil {
			return stats, err
		}
		messageContent = append(messageContent, map[string]any{"type": "refusal", "refusal": refusal})
	}
	if messageStarted {
		messageItem := map[string]any{"id": "msg_" + requestID, "type": "message", "status": "completed", "role": "assistant", "content": messageContent}
		if err := eventWriter.write("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": messageOutputIndex, "item": messageItem}); err != nil {
			return stats, err
		}
	}
	for callIndex, call := range calls {
		if call.ID == "" {
			call.ID = toolCallIDs[callIndex]
			if call.ID == "" {
				call.ID = fmt.Sprintf("call_%s_%d", requestID, callIndex)
			}
		}
		item := proxyToolCallItem(requestID, callIndex, call)
		outputIndex := nextOutputIndex
		nextOutputIndex++
		if namespace, name, custom := translate.DecodeCustomToolName(call.Name); custom {
			input := ""
			var payload struct {
				Input string `json:"input"`
			}
			if json.Unmarshal([]byte(call.Arguments), &payload) == nil {
				input = payload.Input
			} else {
				input = call.Arguments
			}
			added := map[string]any{"id": item["id"], "type": "custom_tool_call", "status": "in_progress", "call_id": call.ID, "name": name, "input": ""}
			if namespace != "" {
				added["namespace"] = namespace
			}
			if err := eventWriter.write("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": outputIndex, "item": added}); err != nil {
				return stats, err
			}
			if input != "" {
				if err := eventWriter.write("response.custom_tool_call_input.delta", map[string]any{"type": "response.custom_tool_call_input.delta", "output_index": outputIndex, "item_id": item["id"], "call_id": call.ID, "delta": input}); err != nil {
					return stats, err
				}
			}
			if err := eventWriter.write("response.custom_tool_call_input.done", map[string]any{"type": "response.custom_tool_call_input.done", "output_index": outputIndex, "item_id": item["id"], "call_id": call.ID, "name": name, "input": input}); err != nil {
				return stats, err
			}
		} else {
			if err := eventWriter.write("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": outputIndex, "item": map[string]any{"id": item["id"], "type": "function_call", "status": "in_progress", "call_id": call.ID, "name": call.Name, "arguments": ""}}); err != nil {
				return stats, err
			}
			// The normalized string goes out once, as a single delta followed by
			// done: clients that concatenate deltas get the same text as clients
			// that read the done event, and neither ever sees a broken fragment.
			if call.Arguments != "" {
				if err := eventWriter.write("response.function_call_arguments.delta", map[string]any{"type": "response.function_call_arguments.delta", "output_index": outputIndex, "item_id": item["id"], "call_id": call.ID, "name": call.Name, "delta": call.Arguments}); err != nil {
					return stats, err
				}
			}
			if err := eventWriter.write("response.function_call_arguments.done", map[string]any{"type": "response.function_call_arguments.done", "output_index": outputIndex, "item_id": item["id"], "call_id": call.ID, "name": call.Name, "arguments": call.Arguments}); err != nil {
				return stats, err
			}
		}
		if err := eventWriter.write("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": outputIndex, "item": item}); err != nil {
			return stats, err
		}
	}
	terminal := responsesTerminalForFinishReason(output.finishReason)
	response := responsesResponse(
		requestID, model, content, output.reasoning.String(), calls,
		derefInt(stats.PromptTokens), derefInt(stats.CompletionTokens), output.finishReason,
		stats.CacheReadTokens, stats.CacheWriteTokens, stats.CachedTokens, stats.ReasoningTokens,
	)
	if refusal != "" {
		response["output"] = responsesOutputItemsWithRefusal(requestID, content, refusal, output.reasoning.String(), calls)
	}
	if err := eventWriter.write(terminal.event, map[string]any{"type": terminal.event, "response": response}); err != nil {
		return stats, err
	}
	stats.GatewaySynthesizedDone = true
	return stats, nil
}

// writeToolArguments emits one normalized input_json_delta per tool block. The
// Anthropic wire format has no way to retract a delta, so the arguments are
// buffered to block-close time; that keeps a damaged buffer from reaching the
// client as fragments that never parse.
func writeToolArguments(writer io.Writer, output *streamedChatOutput, toolBlocks map[int]int, requestID, model string) error {
	if output == nil {
		return nil
	}
	indexes := make([]int, 0, len(toolBlocks))
	for index := range toolBlocks {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	for _, index := range indexes {
		blockIndex := toolBlocks[index]
		call := output.toolCalls[index]
		if call == nil || strings.TrimSpace(call.Arguments) == "" {
			continue
		}
		arguments, changed := translate.NormalizeToolCallArguments(call.Arguments)
		if changed {
			log.Printf("tool call arguments normalized request_id=%q model=%q tool=%q truncated=%v", requestID, model, call.Name, !json.Valid([]byte(strings.TrimSpace(call.Arguments))))
		}
		if err := writeSSEEvent(writer, "content_block_delta", map[string]any{"type": "content_block_delta", "index": blockIndex, "delta": map[string]string{"type": "input_json_delta", "partial_json": arguments}}); err != nil {
			return err
		}
	}
	return nil
}

func resolvedCallIndex(output *streamedChatOutput, position int) (int, bool) {
	if output == nil || position >= len(output.resolved) {
		return 0, false
	}
	return output.resolved[position], true
}

func sortedBlockIndexes(blocks map[int]int) []int {
	indexes := make([]int, 0, len(blocks))
	for _, blockIndex := range blocks {
		indexes = append(indexes, blockIndex)
	}
	sort.Ints(indexes)
	return indexes
}

func derefInt(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}
