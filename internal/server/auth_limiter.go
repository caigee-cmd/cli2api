package server

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	consoleAuthFailureLimit   = 10
	consoleAuthFailureWindow  = time.Minute
	consoleAuthBlockDuration  = time.Minute
	consoleAuthLimiterEntries = 4096
)

type consoleAuthEntry struct {
	failures     int
	windowStart  time.Time
	blockedUntil time.Time
	lastSeen     time.Time
}

// consoleAuthLimiter slows repeated console-key guessing without slowing
// successful console traffic. It is intentionally keyed by the direct peer,
// not a client-controlled forwarding header; a reverse proxy deployment should
// run this behind a trusted proxy policy before enabling forwarded headers.
type consoleAuthLimiter struct {
	mu         sync.Mutex
	entries    map[string]*consoleAuthEntry
	now        func() time.Time
	maxEntries int
}

func newConsoleAuthLimiter() *consoleAuthLimiter {
	return &consoleAuthLimiter{
		entries:    make(map[string]*consoleAuthEntry),
		now:        time.Now,
		maxEntries: consoleAuthLimiterEntries,
	}
}

func (l *consoleAuthLimiter) allow(client string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entries[client]
	if entry == nil {
		return true, 0
	}
	if now.Before(entry.blockedUntil) {
		return false, entry.blockedUntil.Sub(now)
	}
	if !entry.windowStart.IsZero() && now.Sub(entry.windowStart) >= consoleAuthFailureWindow {
		entry.failures = 0
		entry.windowStart = time.Time{}
	}
	return true, 0
}

func (l *consoleAuthLimiter) failure(client string) {
	if l == nil {
		return
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	entry := l.entries[client]
	if entry == nil {
		entry = &consoleAuthEntry{windowStart: now}
		l.entries[client] = entry
	}
	if !entry.windowStart.IsZero() && now.Sub(entry.windowStart) >= consoleAuthFailureWindow {
		entry.failures = 0
		entry.windowStart = now
	}
	entry.failures++
	entry.lastSeen = now
	if entry.failures >= consoleAuthFailureLimit {
		entry.blockedUntil = now.Add(consoleAuthBlockDuration)
		entry.failures = 0
		entry.windowStart = time.Time{}
	}
}

func (l *consoleAuthLimiter) success(client string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.entries, client)
	l.mu.Unlock()
}

func (l *consoleAuthLimiter) pruneLocked(now time.Time) {
	for key, entry := range l.entries {
		if now.Before(entry.blockedUntil) {
			continue
		}
		if entry.lastSeen.IsZero() || now.Sub(entry.lastSeen) >= consoleAuthFailureWindow {
			delete(l.entries, key)
		}
	}
	if l.maxEntries <= 0 || len(l.entries) < l.maxEntries {
		return
	}
	for len(l.entries) >= l.maxEntries {
		var oldestKey string
		var oldest time.Time
		for key, entry := range l.entries {
			if oldestKey == "" || entry.lastSeen.Before(oldest) {
				oldestKey = key
				oldest = entry.lastSeen
			}
		}
		if oldestKey == "" {
			return
		}
		delete(l.entries, oldestKey)
	}
}

func consoleAuthClientKey(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	raw := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(raw); err == nil && host != "" {
		return host
	}
	if ip := net.ParseIP(raw); ip != nil {
		return ip.String()
	}
	if raw == "" {
		return "unknown"
	}
	return raw
}
