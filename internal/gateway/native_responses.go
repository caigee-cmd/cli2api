package gateway

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/stream"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// RelayNativeResponsesStream relays an upstream OpenAI Responses SSE body
// while recording frame diagnostics, first-token timing, terminal status, and
// token usage. The upstream supplies the Responses events.
//
// Frames needing text cleanup or namespace tool-name restoration are rewritten.
// Other frames retain the upstream representation.
func RelayNativeResponsesStream(writer io.Writer, body io.Reader, names map[string]translate.ResponseToolName) (stats StreamRelayStats, err error) {
	countedBody := &countingReader{Reader: body}
	defer func() { stats.BytesRead = countedBody.Bytes() }()
	scanBuf := stream.AcquireScanBuf()
	defer stream.ReleaseScanBuf(scanBuf)
	scanner := bufio.NewScanner(countedBody)
	scanner.Buffer(*scanBuf, maxSSELineSize)
	var frame []string
	var textRelay responsesTextRelay
	emit := func(lines []string, data string, visibleTextDelta bool) error {
		if _, err := io.WriteString(writer, restoreNativeFrameToolNames(lines, data, names)); err != nil {
			return newStreamWriteError(err)
		}
		if visibleTextDelta {
			stats.SawOutput = true
			if stats.FirstTokenAt == nil {
				now := time.Now()
				stats.FirstTokenAt = &now
			}
		}
		return nil
	}
	flush := func() error {
		if len(frame) == 0 {
			return nil
		}
		eventName, data := parseSSEFrame(frame)
		stats.SSEEventCount++
		payload := strings.TrimSpace(data)
		event, parsed := translate.ParseResponsesEvent(payload)
		writeErr := textRelay.write(frame, payload, event.Type, emit)
		frame = frame[:0]
		switch {
		case eventName != "message":
			stats.LastEvent = eventName
		case parsed:
			stats.LastEvent = event.Type
		case payload != "":
			stats.LastEvent = eventName
		}
		if !stats.SawOutput && event.Type != "response.output_text.delta" {
			stats.SawOutput = event.HasOutput(payload)
		}
		stats.SawUpstreamDone = stats.SawUpstreamDone || event.Terminal
		if writeErr != nil {
			return writeErr
		}
		if classified := classifyStreamSSEError(eventName, data); classified != nil {
			// The upstream error frame was already relayed verbatim; record it
			// as the terminal status so the handler does not append a second
			// synthesized error event.
			stats.SawUpstreamDone = true
			stats.FinishReason = "error"
			return classified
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
			return executor.ClassifyUpstreamBody(0, payload)
		}
		return nil
	}
	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := flush(); err != nil {
				return stats, err
			}
			if stats.SawUpstreamDone {
				stats.SawDone = true
				return stats, nil
			}
			continue
		}
		frame = append(frame, line)
	}
	if err := scanner.Err(); err != nil {
		return stats, executor.StreamReadError(err)
	}
	if err := flush(); err != nil {
		return stats, err
	}
	if err := textRelay.flushHeld(false, emit); err != nil {
		return stats, err
	}
	if !stats.SawUpstreamDone {
		return stats, executor.StreamIncompleteError()
	}
	stats.SawDone = true
	return stats, nil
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
	if !translate.RestoreResponseToolNames(payload, names) {
		// Frame mentioned a flattened name as user content only — keep bytes.
		return original
	}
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
