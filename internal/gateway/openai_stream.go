package gateway

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
)

const maxSSELineSize = 16 * 1024 * 1024

type StreamFlushWriter struct {
	W  http.ResponseWriter
	RC *http.ResponseController
}

func newStreamFlushWriter(w http.ResponseWriter) (StreamFlushWriter, bool) {
	if _, ok := w.(http.Flusher); ok {
		return StreamFlushWriter{W: w, RC: http.NewResponseController(w)}, true
	}
	// Since Go 1.20 ResponseController also recognizes a FlushError method even
	// when the writer does not expose the legacy error-less Flusher interface.
	if _, ok := w.(interface{ FlushError() error }); ok {
		return StreamFlushWriter{W: w, RC: http.NewResponseController(w)}, true
	}
	return StreamFlushWriter{}, false
}

func (w StreamFlushWriter) Write(data []byte) (int, error) {
	n, err := w.W.Write(data)
	if err != nil {
		return n, err
	}
	if n > 0 && w.RC != nil {
		if flushErr := w.RC.Flush(); flushErr != nil {
			return n, &StreamRelayWriteError{err: flushErr}
		}
	}
	return n, err
}

func flushResponse(w http.ResponseWriter) error {
	if w == nil {
		return nil
	}
	return http.NewResponseController(w).Flush()
}

type StreamRelayStats struct {
	PromptTokens     *int
	CompletionTokens *int
	CacheReadTokens  *int
	CacheWriteTokens *int
	CachedTokens     *int
	ReasoningTokens  *int
	UsageSource      string
	Credits          *float64
	ConsumedCredits  *float64
	Model            string
	FinishReason     string
	FirstTokenAt     *time.Time
	SSEEventCount    int
	BytesRead        int64
	LastEvent        string
	SawDone          bool
	// UpstreamTerminal is done, error, eof, or none. It records what the
	// upstream sent, not whether the client received it.
	UpstreamTerminal string
	// DownstreamDone is true only after the terminal frame for this protocol
	// was written and flushed successfully.
	DownstreamDone bool
	// DownstreamTerminal is done/error/none: what the relay wrote as the final
	// frame for this protocol. DownstreamDone carries the successful-write bit.
	DownstreamTerminal string
	// FlushState is ok/error for the final downstream flush. A write that
	// returned success but could not flush did not deliver the frame.
	FlushState string
	// RequestState mirrors the executor's send fact for the accepted attempt.
	RequestState string
	// RelayEndAt is when the relay loop finished; it anchors the decode-window
	// throughput and TPOT calculations.
	RelayEndAt time.Time
	// OutputTPS is the full-request output rate (completion tokens / E2E).
	OutputTPS float64
	// DecodeTPS is the decode-only output rate over the generation window.
	DecodeTPS float64
	// TPOT is the decode-window time per output token, seconds/token.
	TPOT float64
	// Completeness is the delivery verdict derived from terminal facts.
	Completeness string
}

type countingReader struct {
	reader io.Reader
	bytes  int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.bytes += int64(n)
	return n, err
}

type StreamRelayWriteError struct {
	err error
}

func (e *StreamRelayWriteError) Error() string {
	if e == nil || e.err == nil {
		return "stream write error"
	}
	return "stream write error: " + e.err.Error()
}

func (e *StreamRelayWriteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}

func RelayOpenAIStream(w http.ResponseWriter, body io.Reader, requests ...toolcall.Request) (stats StreamRelayStats, returnErr error) {
	body, stopFirstFrame := guardFirstFrame(body)
	defer stopFirstFrame()
	countedBody := &countingReader{reader: body}
	defer func() { stats.BytesRead = countedBody.bytes }()
	var writer io.Writer = w
	if flushWriter, ok := newStreamFlushWriter(w); ok {
		writer = flushWriter
	}

	scanner := bufio.NewScanner(countedBody)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineSize)
	var frame []string
	normalizer := newOpenAIToolNormalizer(requests...)
	defer func() {
		if normalizer.canonical != nil && normalizer.canonicalErr == nil {
			stats.FinishReason = normalizer.canonicalFinishReason()
		}
	}()
	argsFlushed := false

	flushToolArguments := func() error {
		if argsFlushed {
			return nil
		}
		argsFlushed = true
		frames := normalizer.flushFrames()
		if normalizer.canonicalErr != nil {
			wrapped := gatewayToolValidationError(normalizer.canonicalErr)
			normalizer.canonicalErr = wrapped
			_ = writeStructuredStreamError(writer, wrapped)
			return wrapped
		}
		if len(frames) == 0 {
			return nil
		}
		for _, payload := range frames {
			encoded, err := json.Marshal(payload)
			if err != nil {
				continue
			}
			if err := writeSSEString(writer, "data: "+string(encoded)+"\n\n"); err != nil {
				return err
			}
		}
		return nil
	}

	flushFrame := func() error {
		if len(frame) == 0 {
			return nil
		}
		eventName, data := parseSSEFrame(frame)
		stats.SSEEventCount++
		stats.LastEvent = eventName
		if classifiedErr := classifyStreamSSEError(eventName, data); classifiedErr != nil {
			if err := writeStructuredStreamError(writer, classifiedErr); err != nil {
				return err
			}
			stats.UpstreamTerminal = "error"
			// A structured error is terminal, even if the upstream does not
			// close the socket or follows it with a synthetic [DONE].
			return classifiedErr
		}
		// Each data line is handled on its own: upstreams differ on whether they
		// put one JSON payload per line, and a frame may bundle content, usage and
		// [DONE] together. Tool-call fragments are absorbed and withheld here so
		// a damaged buffer never reaches the client as fragments.
		frameDone := false
		lines := make([]string, 0, len(frame))
		for _, rawLine := range frame {
			line := strings.TrimSuffix(rawLine, "\r")
			if strings.TrimSpace(line) == "" {
				continue
			}
			if !strings.HasPrefix(line, "data:") {
				lines = append(lines, line)
				continue
			}
			payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if payload == "[DONE]" {
				if err := flushToolArguments(); err != nil {
					return err
				}
				frameDone = true
				lines = append(lines, line)
				break
			}
			if payload != "" {
				var decoded map[string]any
				if json.Unmarshal([]byte(payload), &decoded) == nil {
					if _, ok := decoded["choices"]; ok {
						if stats.FirstTokenAt == nil && SSEDeltaHasToken(line) {
							now := time.Now()
							stats.FirstTokenAt = &now
						}
						if relayed := normalizer.absorb(decoded); relayed == nil {
							continue
						} else if encoded, err := json.Marshal(relayed); err == nil {
							line = "data: " + string(encoded)
						}
						if normalizer.finish != "" {
							if err := flushToolArguments(); err != nil {
								return err
							}
							if normalizer.canonical != nil {
								stats.FinishReason = normalizer.canonicalFinishReason()
							}
						}
					}
				}
			}
			lines = append(lines, line)
		}
		for _, line := range lines {
			if fr := SSEDeltaFinishReason(line); fr != "" {
				stats.FinishReason = fr
			}
			if usage, ok := ParseStreamUsageLine(line); ok {
				usage.FirstTokenAt = stats.FirstTokenAt
				usage.SSEEventCount = stats.SSEEventCount
				usage.BytesRead = stats.BytesRead
				usage.LastEvent = stats.LastEvent
				usage.SawDone = stats.SawDone
				usage.FinishReason = stats.FinishReason
				stats = usage
			}
		}
		if err := writeSSEString(writer, strings.Join(lines, "\n")+"\n\n"); err != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			return err
		}
		stats.SawDone = frameDone
		if frameDone {
			stats.UpstreamTerminal = "done"
			stats.DownstreamDone = true
			stats.DownstreamTerminal, stats.FlushState = "done", "ok"
		}
		frame = nil
		return nil
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flushFrame(); err != nil {
				return stats, err
			}
			if stats.SawDone {
				return stats, nil
			}
			continue
		}
		frame = append(frame, line)
	}
	if err := scanner.Err(); err != nil {
		stats.UpstreamTerminal = "eof"
		streamErr := executor.StreamReadError(err)
		if writeErr := writeStructuredStreamError(writer, streamErr); writeErr != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			return stats, writeErr
		}
		stats.DownstreamTerminal, stats.FlushState = "error", "ok"
		return stats, streamErr
	}
	if err := flushFrame(); err != nil {
		return stats, err
	}
	if !stats.SawDone {
		if stats.FinishReason != "" && (stats.FirstTokenAt != nil || stats.SSEEventCount > 0) {
			stats.SawDone = true
			stats.UpstreamTerminal = "done"
			if err := flushToolArguments(); err != nil {
				return stats, err
			}
			if err := writeSSEString(writer, "data: [DONE]\n\n"); err != nil {
				stats.DownstreamTerminal, stats.FlushState = "error", "error"
				return stats, err
			}
			stats.DownstreamDone = true
			stats.DownstreamTerminal, stats.FlushState = "done", "ok"
			return stats, nil
		}
		stats.UpstreamTerminal = "eof"
		streamErr := executor.StreamIncompleteError()
		if writeErr := writeStructuredStreamError(writer, streamErr); writeErr != nil {
			stats.DownstreamTerminal, stats.FlushState = "error", "error"
			return stats, writeErr
		}
		stats.DownstreamTerminal, stats.FlushState = "error", "ok"
		return stats, streamErr
	}
	if stats.SawDone && !stats.DownstreamDone {
		// The upstream terminal frame was seen but its write failed; the
		// caller must not record success.
		return stats, &StreamRelayWriteError{err: errors.New("terminal frame was not delivered")}
	}
	return stats, nil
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
	typ := openaiErrorType(classified)
	message := executor.PublicErrorMessage(classified)
	if message == "" {
		message = code
	}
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
	if writeErr := writeSSEString(writer, "data: "+string(payload)+"\n\n"); writeErr != nil {
		return writeErr
	}
	return nil
}

func parseSSEFrame(lines []string) (eventName, data string) {
	eventName = "message"
	dataLines := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			if eventName == "" {
				eventName = "message"
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			if strings.HasPrefix(value, " ") {
				value = value[1:]
			}
			dataLines = append(dataLines, value)
		}
	}
	return eventName, strings.Join(dataLines, "\n")
}

func classifyStreamSSEError(eventName, data string) error {
	return executor.ClassifyStreamEvent(eventName, data)
}

func IsStreamClientDisconnect(err error) bool {
	var writeErr *StreamRelayWriteError
	return errors.As(err, &writeErr)
}

func SSEDeltaFinishReason(line string) string {
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return ""
	}
	var parsed struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil || len(parsed.Choices) == 0 {
		return ""
	}
	return parsed.Choices[0].FinishReason
}

func SSEDeltaHasToken(line string) bool {
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return false
	}
	var parsed struct {
		Choices []struct {
			Delta struct {
				Content          json.RawMessage `json:"content"`
				ReasoningContent json.RawMessage `json:"reasoning_content"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(payload), &parsed) != nil || len(parsed.Choices) == 0 {
		return false
	}
	delta := parsed.Choices[0].Delta
	return jsonHasText(delta.Content) || jsonHasText(delta.ReasoningContent) || jsonHasArray(delta.ToolCalls)
}

func jsonHasText(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return strings.TrimSpace(text) != ""
	}
	var parts []any
	if json.Unmarshal(raw, &parts) == nil {
		return len(parts) > 0
	}
	return true
}

func jsonHasArray(raw json.RawMessage) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	var parts []any
	if json.Unmarshal(raw, &parts) != nil {
		return false
	}
	return len(parts) > 0
}

func firstInt(values ...*int) *int {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func ParseStreamUsageLine(line string) (StreamRelayStats, bool) {
	payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if payload == "" || payload == "[DONE]" {
		return StreamRelayStats{}, false
	}
	var parsed struct {
		Model string `json:"model"`
		Usage *struct {
			PromptTokens             *int     `json:"prompt_tokens"`
			CompletionTokens         *int     `json:"completion_tokens"`
			CacheReadTokens          *int     `json:"cache_read_tokens"`
			CacheReadInputTokens     *int     `json:"cache_read_input_tokens"`
			CachedTokens             *int     `json:"cached_tokens"`
			CachedContentTokenCount  *int     `json:"cached_content_token_count"`
			CacheWriteTokens         *int     `json:"cache_write_tokens"`
			CacheCreationInputTokens *int     `json:"cache_creation_input_tokens"`
			PromptCacheHitTokens     *int     `json:"prompt_cache_hit_tokens"`
			Source                   string   `json:"source"`
			Credits                  *float64 `json:"credits"`
			Credit                   *float64 `json:"credit"`
			PromptDetails            struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			InputDetails struct {
				CachedTokens     *int `json:"cached_tokens"`
				CacheWriteTokens *int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
			OutputDetails struct {
				ReasoningTokens *int `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(payload), &parsed); err != nil || parsed.Usage == nil {
		return StreamRelayStats{}, false
	}
	credits := parsed.Usage.Credits
	if credits == nil {
		credits = parsed.Usage.Credit
	}
	cacheRead := firstInt(
		parsed.Usage.CacheReadTokens,
		parsed.Usage.CacheReadInputTokens,
		parsed.Usage.PromptDetails.CachedTokens,
		parsed.Usage.InputDetails.CachedTokens,
		parsed.Usage.PromptCacheHitTokens,
		parsed.Usage.CachedTokens,
		parsed.Usage.CachedContentTokenCount,
	)
	cacheWrite := firstInt(parsed.Usage.CacheWriteTokens, parsed.Usage.CacheCreationInputTokens, parsed.Usage.InputDetails.CacheWriteTokens)
	cachedTokens := firstInt(parsed.Usage.PromptDetails.CachedTokens, parsed.Usage.InputDetails.CachedTokens, cacheRead)
	source := firstNonEmpty(parsed.Usage.Source, "upstream")
	if parsed.Usage.PromptTokens == nil && parsed.Usage.CompletionTokens == nil && cacheRead == nil && cacheWrite == nil && parsed.Usage.OutputDetails.ReasoningTokens == nil {
		source = "estimate"
	}
	return StreamRelayStats{
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		CachedTokens:     cachedTokens,
		ReasoningTokens:  parsed.Usage.OutputDetails.ReasoningTokens,
		UsageSource:      source,
		Credits:          credits,
		Model:            parsed.Model,
	}, true
}
