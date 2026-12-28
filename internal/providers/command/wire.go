package command

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// ndjsonMaxLine bounds a single NDJSON line. Tool-call input deltas carry JSON
// fragments and large tool outputs can be long, so the reader must not use
// bufio.Scanner's default 64KB limit.
const ndjsonMaxLine = 8 * 1024 * 1024

// generateEvent is one decoded NDJSON line from /alpha/generate. A single
// logical block (reasoning / text / tool call) is keyed by id so blocks can
// interleave.
type generateEvent struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	ToolCallID   string          `json:"toolCallId"`
	ToolName     string          `json:"toolName"`
	Name         string          `json:"name"`
	Text         string          `json:"text"`
	Delta        string          `json:"delta"`
	Input        json.RawMessage `json:"input"`
	Args         json.RawMessage `json:"args"`
	FinishReason string          `json:"finishReason"`
	Usage        *eventUsage     `json:"usage"`
	TotalUsage   *eventUsage     `json:"totalUsage"`
	Error        json.RawMessage `json:"error"`
	Message      string          `json:"message"`
}

type eventUsage struct {
	InputTokens       int `json:"inputTokens"`
	OutputTokens      int `json:"outputTokens"`
	TotalTokens       int `json:"totalTokens"`
	CachedInputTokens int `json:"cachedInputTokens"`
	InputTokenDetails struct {
		NoCacheTokens   int `json:"noCacheTokens"`
		CacheReadTokens int `json:"cacheReadTokens"`
	} `json:"inputTokenDetails"`
	Raw struct {
		PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	} `json:"raw"`
}

// cacheReadTokens reports cache hits across the shapes the gateway uses.
func (u *eventUsage) cacheReadTokens() int {
	if u == nil {
		return 0
	}
	if u.CachedInputTokens > 0 {
		return u.CachedInputTokens
	}
	if u.InputTokenDetails.CacheReadTokens > 0 {
		return u.InputTokenDetails.CacheReadTokens
	}
	if u.Raw.PromptCacheHitTokens > 0 {
		return u.Raw.PromptCacheHitTokens
	}
	return 0
}

// toolEventID resolves the id used to key a tool block. Per-delta events use
// `id`; the final redundant `tool-call` event uses `toolCallId`.
func (e generateEvent) toolEventID() string {
	if strings.TrimSpace(e.ID) != "" {
		return strings.TrimSpace(e.ID)
	}
	return strings.TrimSpace(e.ToolCallID)
}

func (e generateEvent) toolEventName() string {
	return firstNonEmpty(e.ToolName, e.Name)
}

// usage prefers `usage` (finish-step) and falls back to `totalUsage` (finish).
// The gateway emits both terminal events in one stream; only one carries the
// numbers, so callers must not assume `usage` is always present.
func (e generateEvent) usage() *eventUsage {
	if e.Usage != nil {
		return e.Usage
	}
	return e.TotalUsage
}

// streamStats is what the reader saw on the wire. A stream that ends without a
// terminal event is otherwise indistinguishable from a clean close, and the only
// trace an operator gets is a constant error string; recording the shape lets a
// later report say whether the upstream cut the answer mid-sentence, aborted
// before producing anything, or never sent a single event. It applies to every
// stream that closes without a terminal event, content or not.
type streamStats struct {
	events      int
	lastType    string
	contentSeen bool
	bytesRead   int
}

// contentEventTypes are the event types that carry real output. `start` and
// `start-step` are excluded on purpose: an upstream that emits only the envelope
// and then closes produced nothing the caller can use.
var contentEventTypes = map[string]bool{
	"reasoning-delta":  true,
	"text-delta":       true,
	"tool-input-start": true,
	"tool-input-delta": true,
	"tool-input-end":   true,
	"tool-call":        true,
}

func (s *streamStats) observe(event generateEvent) {
	s.events++
	s.lastType = event.Type
	if contentEventTypes[event.Type] {
		s.contentSeen = true
	}
}

// countingReader counts raw bytes the stream reader consumed, so describe()
// can report how much the upstream actually sent before it cut the stream.
type countingReader struct {
	r       io.Reader
	n       int64
	onBytes func(int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.n += int64(n)
		if c.onBytes != nil {
			c.onBytes(c.n)
		}
	}
	return n, err
}

// describe renders the observed shape for the truncation error. It never
// includes prompt or completion content, only counters and event type names.
func (s *streamStats) describe() string {
	last := s.lastType
	if last == "" {
		last = "none"
	}
	return fmt.Sprintf("%d events, %d bytes, last type %q, content=%t",
		s.events, s.bytesRead, last, s.contentSeen)
}

// contentDeltaNDJSON is the cheap gate before the full generateEvent decode.
// text-delta / reasoning-delta lines without tool, usage, finish, or error
// fields take a smaller typed struct (same idea as Kimi / custom SSE gates).
func contentDeltaNDJSON(line string) bool {
	if strings.Contains(line, `"type":"text-delta"`) || strings.Contains(line, `"type": "text-delta"`) {
		return !ndjsonHasHeavyFields(line)
	}
	if strings.Contains(line, `"type":"reasoning-delta"`) || strings.Contains(line, `"type": "reasoning-delta"`) {
		return !ndjsonHasHeavyFields(line)
	}
	return false
}

func ndjsonHasHeavyFields(line string) bool {
	// text/reasoning deltas carry `text` only. Anything that looks like a tool
	// fragment, finish, usage, or error must take the full generateEvent decode.
	return strings.Contains(line, `"input"`) ||
		strings.Contains(line, `"args"`) ||
		strings.Contains(line, `"finishReason"`) ||
		strings.Contains(line, `"usage"`) ||
		strings.Contains(line, `"totalUsage"`) ||
		strings.Contains(line, `"error"`) ||
		strings.Contains(line, `"toolCallId"`) ||
		strings.Contains(line, `"toolName"`)
}

func plainContentDeltaEvent(line string) (generateEvent, bool) {
	var plain struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(line), &plain) != nil || plain.Type == "" {
		return generateEvent{}, false
	}
	return generateEvent{Type: plain.Type, ID: plain.ID, Text: plain.Text}, true
}

// streamEventsObserved parses the NDJSON body line by line. Blank lines are
// skipped; malformed lines are tolerated (a stray keep-alive must not kill the
// stream). Every well-formed event is recorded in stats so a later truncation
// error can describe the observed stream shape.
func streamEventsObserved(r io.Reader, stats *streamStats, onEvent func(generateEvent) error) error {
	source := r
	if stats != nil {
		source = &countingReader{r: r, onBytes: func(n int64) { stats.bytesRead = int(n) }}
	}
	reader := bufio.NewReaderSize(source, 64*1024)
	for {
		line, err := readLine(reader)
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				var event generateEvent
				ok := false
				if contentDeltaNDJSON(trimmed) {
					if plain, plainOK := plainContentDeltaEvent(trimmed); plainOK {
						event, ok = plain, true
					}
				}
				if !ok {
					if json.Unmarshal([]byte(trimmed), &event) == nil && event.Type != "" {
						ok = true
					}
				}
				if ok {
					if stats != nil {
						stats.observe(event)
					}
					if cbErr := onEvent(event); cbErr != nil {
						return cbErr
					}
				}
			}
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

// readLine returns one line without its trailing newline. It avoids
// bufio.Scanner's fixed buffer ceiling so large tool deltas do not truncate.
func readLine(reader *bufio.Reader) ([]byte, error) {
	var buffer []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		buffer = append(buffer, chunk...)
		if err == bufio.ErrBufferFull {
			if len(buffer) > ndjsonMaxLine {
				return buffer, nil
			}
			continue
		}
		if err != nil {
			return trimEOL(buffer), err
		}
		return trimEOL(buffer), nil
	}
}

func trimEOL(line []byte) []byte {
	line = append([]byte(nil), line...)
	for len(line) > 0 && (line[len(line)-1] == '\n' || line[len(line)-1] == '\r') {
		line = line[:len(line)-1]
	}
	return line
}

// errorFromEvent extracts a classified error from an `error` event. The gateway
// emits errors either as {"type":"error","message":…} or
// {"type":"error","error":{...}}.
func errorFromEvent(event generateEvent) error {
	if msg := strings.TrimSpace(event.Message); msg != "" {
		return newProviderError(502, msg)
	}
	if len(event.Error) > 0 && string(event.Error) != "null" {
		return newProviderError(502, string(event.Error))
	}
	return newProviderError(502, "command code stream error")
}
