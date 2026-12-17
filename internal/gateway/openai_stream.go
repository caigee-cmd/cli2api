package gateway

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

const maxSSELineSize = 16 * 1024 * 1024

type StreamFlushWriter struct {
	W http.ResponseWriter
	F http.Flusher
}

func (w StreamFlushWriter) Write(data []byte) (int, error) {
	n, err := w.W.Write(data)
	if n > 0 {
		w.F.Flush()
	}
	return n, err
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

func RelayOpenAIStream(w http.ResponseWriter, body io.Reader) (stats StreamRelayStats, returnErr error) {
	return RelayOpenAIStreamWithToolNames(w, body, nil)
}

// RelayOpenAIStreamWithToolNames is RelayOpenAIStream plus the request-local
// function-name restore map. Upstream receives portable names; the client must
// see the names it declared.
func RelayOpenAIStreamWithToolNames(w http.ResponseWriter, body io.Reader, toolNames map[string]string) (stats StreamRelayStats, returnErr error) {
	countedBody := &countingReader{reader: body}
	defer func() { stats.BytesRead = countedBody.bytes }()
	var writer io.Writer = w
	if flusher, ok := w.(http.Flusher); ok {
		writer = StreamFlushWriter{W: w, F: flusher}
	}

	scanner := bufio.NewScanner(countedBody)
	scanner.Buffer(make([]byte, 0, 64*1024), maxSSELineSize)
	sawDone := false
	var frame []string
	var streamErr error
	normalizer := newOpenAIToolNormalizer()
	argsFlushed := false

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
				return &StreamRelayWriteError{err: err}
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
			if streamErr == nil {
				streamErr = classifiedErr
			}
			if err := writeStructuredStreamError(writer, classifiedErr); err != nil {
				return err
			}
			frame = nil
			return nil
		}
		// Each data line is handled on its own: upstreams differ on whether they
		// put one JSON payload per line, and a frame may bundle content, usage and
		// [DONE] together. Tool-call fragments are absorbed and withheld here so
		// a damaged buffer never reaches the client as fragments.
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
				sawDone = true
				stats.SawDone = true
				lines = append(lines, line)
				continue
			}
			if payload != "" {
				// Decode/remarsal only when the frame may need tool-args
				// normalization, finish-triggered flush, or tool-name restore.
				// Content/reasoning deltas stay byte-for-byte (same idea as the
				// Anthropic SSE tool-name gate).
				needsToolArgs := frameMentionsOpenAIToolArgs(payload)
				needsNameRestore := len(toolNames) > 0 && frameMentionsChatToolName(payload, toolNames)
				if needsToolArgs || needsNameRestore {
					var decoded map[string]any
					if json.Unmarshal([]byte(payload), &decoded) == nil {
						if _, ok := decoded["choices"]; ok {
							if needsNameRestore {
								restoreOpenAIStreamToolNames(decoded, toolNames)
							}
							if relayed := normalizer.absorb(decoded); relayed == nil {
								if stats.FirstTokenAt == nil && SSEDeltaHasToken(line) {
									now := time.Now()
									stats.FirstTokenAt = &now
								}
								if normalizer.finish != "" {
									if err := flushToolArguments(); err != nil {
										return err
									}
								}
								continue
							} else if encoded, err := json.Marshal(relayed); err == nil {
								line = "data: " + string(encoded)
							}
							if normalizer.finish != "" {
								if err := flushToolArguments(); err != nil {
									return err
								}
							}
						}
					}
				}
				if stats.FirstTokenAt == nil && SSEDeltaHasToken(line) {
					now := time.Now()
					stats.FirstTokenAt = &now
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
		if _, err := io.WriteString(writer, strings.Join(lines, "\n")+"\n\n"); err != nil {
			return &StreamRelayWriteError{err: err}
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
	if !sawDone {
		if stats.FinishReason != "" && (stats.FirstTokenAt != nil || stats.SSEEventCount > 0) {
			sawDone = true
			stats.SawDone = true
			if err := flushToolArguments(); err != nil {
				return stats, err
			}
			if _, err := io.WriteString(writer, "data: [DONE]\n\n"); err != nil {
				return stats, &StreamRelayWriteError{err: err}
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
		return &StreamRelayWriteError{err: writeErr}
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
	var value any
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &value) != nil {
		return false
	}
	return streamValueLooksLikeError(value)
}

func streamValueLooksLikeError(value any) bool {
	object, ok := value.(map[string]any)
	if !ok {
		if nested, ok := value.(string); ok {
			var parsed any
			return json.Unmarshal([]byte(strings.TrimSpace(nested)), &parsed) == nil && streamValueLooksLikeError(parsed)
		}
		return false
	}
	if _, ok := object["choices"]; ok {
		return false
	}
	if _, ok := object["error"]; ok {
		return true
	}
	if nested, ok := object["body"]; ok {
		if streamValueLooksLikeError(nested) {
			return true
		}
	}
	if status, ok := object["status"].(float64); ok && status >= 400 {
		return true
	}
	for _, key := range []string{"code", "msgCode", "kind"} {
		if _, ok := object[key]; ok {
			return true
		}
	}
	if message, ok := object["message"].(string); ok && strings.TrimSpace(message) != "" {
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
	// Pass-through: do not invent usage source "upstream"/"estimate" when the
	// upstream chunk omitted source (or carried an empty usage object).
	source := strings.TrimSpace(parsed.Usage.Source)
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
