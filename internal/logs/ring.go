package logs

import (
	"io"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Entry struct {
	ID        uint64    `json:"id"`
	Time      time.Time `json:"time"`
	Level     string    `json:"level"`
	AccountID string    `json:"account_id,omitempty"`
	Source    string    `json:"source,omitempty"`
	Message   string    `json:"message"`
}

type Ring struct {
	mu      sync.RWMutex
	entries []Entry
	size    int
	start   int // index of the oldest entry once the ring has wrapped
	count   int
	nextID  atomic.Uint64
}

var (
	accountPrefixRe  = regexp.MustCompile(`(?i)\[account=([^\]]+)\]`)
	bearerRe         = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9\-._~+/]+=*`)
	apiKeyAssignRe   = regexp.MustCompile(`(?i)((?:PROXY_API_KEY|api[_-]?key|token)\s*[=:]\s*)(\S+)`)
	initializedKeyRe = regexp.MustCompile(`(?i)(initialized API key(?: and stored it in SQLite)?:\s*)(\S+)`)
	skKeyRe          = regexp.MustCompile(`(?i)\bsk-[A-Za-z0-9_-]{8,}`)
	patKeyRe         = regexp.MustCompile(`(?i)\bpat_[A-Za-z0-9_-]{8,}`)
	userKeyRe        = regexp.MustCompile(`(?i)\buser_[A-Za-z0-9._-]{8,}`)
	jwtRe            = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`)
)

func NewRing(size int) *Ring {
	if size <= 0 {
		size = 2000
	}
	return &Ring{
		entries: make([]Entry, size),
		size:    size,
	}
}

func (r *Ring) Write(p []byte) (int, error) {
	if r == nil {
		return len(p), nil
	}
	text := string(p)
	if text == "" {
		return 0, nil
	}
	for _, line := range splitLines(text) {
		r.appendLine(line)
	}
	return len(p), nil
}

func (r *Ring) Append(message string) Entry {
	return r.appendLine(message)
}

func (r *Ring) Snapshot(afterID uint64, limit, offset int, level, query, accountID string) ([]Entry, int) {
	if r == nil {
		return nil, 0
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	level = strings.ToLower(strings.TrimSpace(level))
	query = strings.ToLower(strings.TrimSpace(query))
	accountID = strings.TrimSpace(accountID)

	r.mu.RLock()
	defer r.mu.RUnlock()
	// Walk newest→oldest so the page is already in console order (no reverse).
	matched := make([]Entry, 0, r.count)
	for i := r.count - 1; i >= 0; i-- {
		entry := r.entries[(r.start+i)%r.size]
		if entry.ID <= afterID {
			continue
		}
		if level != "" && level != "all" && entry.Level != level {
			continue
		}
		if accountID != "" && entry.AccountID != accountID {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(entry.Message), query) &&
			!strings.Contains(strings.ToLower(entry.AccountID), query) {
			continue
		}
		matched = append(matched, entry)
	}
	total := len(matched)
	if offset >= total {
		return []Entry{}, total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	out := make([]Entry, end-offset)
	copy(out, matched[offset:end])
	return out, total
}

func (r *Ring) Latest(limit int) []Entry {
	items, _ := r.Snapshot(0, limit, 0, "", "", "")
	return items
}

func (r *Ring) appendLine(line string) Entry {
	line = strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(line) == "" {
		return Entry{}
	}
	accountID := ""
	if match := accountPrefixRe.FindStringSubmatch(line); len(match) == 2 {
		accountID = strings.TrimSpace(match[1])
	}
	entry := Entry{
		Time:      time.Now().UTC(),
		Level:     detectLevel(line),
		AccountID: accountID,
		Source:    detectSource(line),
		Message:   redactSecrets(line),
	}
	r.mu.Lock()
	entry.ID = r.nextID.Add(1)
	if r.count < r.size {
		r.entries[(r.start+r.count)%r.size] = entry
		r.count++
	} else {
		// Overwrite the oldest slot, then advance. This stays O(1); sliding
		// the whole slice on every line held the write lock for 2000 entries.
		r.entries[r.start] = entry
		r.start = (r.start + 1) % r.size
	}
	r.mu.Unlock()
	return entry
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	parts := strings.Split(text, "\n")
	out := make([]string, 0, len(parts))
	for i, part := range parts {
		if i == len(parts)-1 && part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

func detectLevel(line string) string {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, " error") || strings.Contains(lower, "[error]") || strings.Contains(lower, "failed") || strings.Contains(lower, "panic"):
		return "error"
	case strings.Contains(lower, " warn") || strings.Contains(lower, "[warn]") || strings.Contains(lower, "warning"):
		return "warn"
	default:
		return "info"
	}
}

func detectSource(line string) string {
	switch {
	case strings.Contains(line, "[daemon]"):
		return "daemon"
	case strings.Contains(line, "[sse]"):
		return "sse"
	case strings.Contains(line, "[security]"):
		return "security"
	default:
		return "proxy"
	}
}

func redactSecrets(line string) string {
	line = bearerRe.ReplaceAllString(line, "${1}***")
	line = apiKeyAssignRe.ReplaceAllString(line, "${1}***")
	line = initializedKeyRe.ReplaceAllString(line, "${1}***")
	line = skKeyRe.ReplaceAllString(line, "sk-[redacted]")
	line = patKeyRe.ReplaceAllString(line, "pat_[redacted]")
	line = userKeyRe.ReplaceAllString(line, "user_[redacted]")
	line = jwtRe.ReplaceAllString(line, "[redacted-jwt]")
	return line
}

// RedactSecrets strips credential shapes from a log line.
func RedactSecrets(line string) string { return redactSecrets(line) }

// RedactingWriter wraps w so every chunk written through it is redacted first.
//
// The console ring already redacts when it stores an entry, but the stderr copy
// of the same line was emitted verbatim, so a credential that reached a log
// statement survived in the container log. Both sinks now share one redaction
// pass, and applying it twice is harmless.
type redactingWriter struct {
	w io.Writer
}

// RedactingWriter returns a writer that redacts credential shapes before
// forwarding to w.
func RedactingWriter(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return redactingWriter{w: w}
}

func (w redactingWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if _, err := io.WriteString(w.w, redactSecrets(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
