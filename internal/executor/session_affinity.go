package executor

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

const (
	defaultSessionAffinityTTL      = time.Hour
	defaultSessionAffinityCapacity = 10_000
)

type sessionKeyContextKey struct{}

func WithSessionKey(ctx context.Context, key string) context.Context {
	if strings.TrimSpace(key) == "" {
		return ctx
	}
	return context.WithValue(ctx, sessionKeyContextKey{}, strings.TrimSpace(key))
}

func sessionKeyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	key, _ := ctx.Value(sessionKeyContextKey{}).(string)
	return strings.TrimSpace(key)
}

func contentSessionKey(req translate.ChatRequest) string {
	seed := translate.ContentSessionSeed(req)
	if seed == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("content\x00" + seed))
	return hex.EncodeToString(sum[:])
}

func resolveSessionKey(ctx context.Context, req translate.ChatRequest) string {
	if key := sessionKeyFromContext(ctx); key != "" {
		return key
	}
	return contentSessionKey(req)
}

type sessionBinding struct {
	key       string
	accountID string
	version   uint64
	expiresAt time.Time
}

type SessionAffinityStats struct {
	TTLSeconds       int64  `json:"ttl_seconds"`
	Capacity         int    `json:"capacity"`
	Bindings         int    `json:"bindings"`
	Hits             uint64 `json:"hits"`
	Misses           uint64 `json:"misses"`
	Escapes          uint64 `json:"escapes"`
	Rebindings       uint64 `json:"rebindings"`
	LastEscapeAt     string `json:"last_escape_at,omitempty"`
	LastEscapeReason string `json:"last_escape_reason,omitempty"`
	LastMissReason   string `json:"last_miss_reason,omitempty"`
}

// SessionAffinity is a bounded process-local LRU. Session bindings are a
// routing cache, not durable account state: process restarts intentionally
// clear them.
type SessionAffinity struct {
	mu               sync.Mutex
	ttl              time.Duration
	capacity         int
	entries          map[string]*list.Element
	lru              *list.List
	version          uint64
	hits             uint64
	misses           uint64
	escapes          uint64
	rebindings       uint64
	lastEscapeAt     time.Time
	lastEscapeReason string
	lastMissReason   string
}

func NewSessionAffinity(ttl time.Duration, capacity int) *SessionAffinity {
	if ttl <= 0 {
		ttl = defaultSessionAffinityTTL
	}
	if capacity <= 0 {
		capacity = defaultSessionAffinityCapacity
	}
	return &SessionAffinity{
		ttl:      ttl,
		capacity: capacity,
		entries:  make(map[string]*list.Element, capacity),
		lru:      list.New(),
	}
}

// Peek reads a live binding without changing the LRU, statistics or entries.
// In particular, a capability probe does not delete an expired binding.
func (a *SessionAffinity) Peek(key string) (string, bool) {
	accountID, _, ok := a.peekVersion(key)
	return accountID, ok
}

// peekVersion returns the token for the exact binding observed by a route.
func (a *SessionAffinity) peekVersion(key string) (string, uint64, bool) {
	key = strings.TrimSpace(key)
	if a == nil || key == "" {
		return "", 0, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	element, ok := a.entries[key]
	if !ok {
		return "", 0, false
	}
	binding := element.Value.(sessionBinding)
	if !binding.expiresAt.After(time.Now()) {
		return "", 0, false
	}
	return binding.accountID, binding.version, true
}

func (a *SessionAffinity) Get(key string) (string, bool) {
	if a == nil {
		return "", false
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return "", false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	element, ok := a.entries[key]
	if !ok {
		a.misses++
		a.lastMissReason = "not_found"
		return "", false
	}
	binding := element.Value.(sessionBinding)
	if !binding.expiresAt.After(time.Now()) {
		a.remove(element)
		a.misses++
		a.lastMissReason = "expired"
		return "", false
	}
	a.hits++
	a.lru.MoveToFront(element)
	return binding.accountID, true
}

func (a *SessionAffinity) Bind(key, accountID string) {
	a.bindVersion(key, accountID)
}

// bindVersion identifies this write, even if the account has not changed.
func (a *SessionAffinity) bindVersion(key, accountID string) uint64 {
	key, accountID = strings.TrimSpace(key), strings.TrimSpace(accountID)
	if a == nil || key == "" || accountID == "" {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.version++
	if a.version == 0 { // Reserve zero for a missing binding.
		a.version++
	}
	binding := sessionBinding{key: key, accountID: accountID, version: a.version, expiresAt: time.Now().Add(a.ttl)}
	if element, ok := a.entries[key]; ok {
		previous := element.Value.(sessionBinding)
		if previous.accountID != accountID {
			a.rebindings++
		}
		element.Value = binding
		a.lru.MoveToFront(element)
		return binding.version
	}
	element := a.lru.PushFront(binding)
	a.entries[key] = element
	for a.lru.Len() > a.capacity {
		a.remove(a.lru.Back())
	}
	return binding.version
}

// touchVersion extends only a live, unchanged binding.
func (a *SessionAffinity) touchVersion(key string, version uint64) bool {
	key = strings.TrimSpace(key)
	if a == nil || key == "" || version == 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	element, ok := a.entries[key]
	if !ok {
		return false
	}
	binding := element.Value.(sessionBinding)
	now := time.Now()
	if binding.version != version || !binding.expiresAt.After(now) {
		return false
	}
	binding.expiresAt = now.Add(a.ttl)
	element.Value = binding
	a.lru.MoveToFront(element)
	return true
}

func (a *SessionAffinity) RecordEscape(reason string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.escapes++
	a.lastEscapeAt = time.Now().UTC()
	a.lastEscapeReason = strings.TrimSpace(reason)
	a.mu.Unlock()
}

func (a *SessionAffinity) Stats() SessionAffinityStats {
	if a == nil {
		return SessionAffinityStats{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	lastAt := ""
	if !a.lastEscapeAt.IsZero() {
		lastAt = a.lastEscapeAt.Format(time.RFC3339)
	}
	return SessionAffinityStats{
		TTLSeconds: int64(a.ttl / time.Second), Capacity: a.capacity,
		Bindings: a.lru.Len(), Hits: a.hits, Misses: a.misses,
		Escapes: a.escapes, Rebindings: a.rebindings,
		LastEscapeAt: lastAt, LastEscapeReason: a.lastEscapeReason,
		LastMissReason: a.lastMissReason,
	}
}

func (a *SessionAffinity) Forget(key string) {
	if a == nil {
		return
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if element, ok := a.entries[key]; ok {
		a.remove(element)
	}
}

// forgetVersion cannot remove a newer binding, even on the same account.
func (a *SessionAffinity) forgetVersion(key string, version uint64) bool {
	key = strings.TrimSpace(key)
	if a == nil || key == "" || version == 0 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	element, ok := a.entries[key]
	if !ok || element.Value.(sessionBinding).version != version {
		return false
	}
	a.remove(element)
	return true
}

func (a *SessionAffinity) remove(element *list.Element) {
	if element == nil {
		return
	}
	binding := element.Value.(sessionBinding)
	delete(a.entries, binding.key)
	a.lru.Remove(element)
}
