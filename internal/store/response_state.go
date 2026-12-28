package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	DefaultResponseStateTTL        = 24 * time.Hour
	DefaultResponseStateMaxEntries = 4096
	DefaultResponseStateMaxBytes   = int64(16 << 20)
)

var (
	ErrResponseStateNotFound          = errors.New("response state not found")
	ErrResponseStateCipherUnavailable = errors.New("response state cipher unavailable")
	ErrResponseStateTooLarge          = errors.New("response state exceeds size limit")
	ErrResponseStateExpired           = errors.New("response state already expired")
	ErrInvalidResponseStateLimits     = errors.New("invalid response state limits")
	ErrInvalidResponseStateScope      = errors.New("response state scope required")
)

// ResponseStateCipher is the injected encryption boundary for opaque response
// state. *secrets.Keyring satisfies it directly; the store never creates or
// persists a master key of its own.
type ResponseStateCipher interface {
	Seal(purpose string, plaintext []byte) (string, error)
	Open(purpose string, payload string) ([]byte, error)
}

// ResponseStateLimits bounds stored response state. Zero values use the
// defaults; a smaller positive MaxBytes or MaxEntries causes oldest rows to be
// evicted. TTL is the maximum allowed lifetime for a state row.
type ResponseStateLimits struct {
	MaxEntries int
	MaxBytes   int64
	TTL        time.Duration
}

func (l ResponseStateLimits) normalized() ResponseStateLimits {
	if l.MaxEntries <= 0 {
		l.MaxEntries = DefaultResponseStateMaxEntries
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = DefaultResponseStateMaxBytes
	}
	if l.TTL <= 0 {
		l.TTL = DefaultResponseStateTTL
	}
	return l
}

func (l ResponseStateLimits) validate() error {
	if l.MaxEntries < 0 || l.MaxBytes < 0 || l.TTL < 0 {
		return ErrInvalidResponseStateLimits
	}
	return nil
}

// ResponseState is one opaque conversation/response state row. Payload is the
// plaintext supplied to PutResponseState; Ciphertext is the sealed value
// persisted in SQLite (or supplied to PutEncryptedResponseState when the
// caller performs encryption itself).
type ResponseState struct {
	APIKeyID   string        `json:"api_key_id"`
	SessionID  string        `json:"session_id"`
	ResponseID string        `json:"response_id"`
	Payload    []byte        `json:"payload,omitempty"`
	Ciphertext []byte        `json:"ciphertext,omitempty"`
	SizeBytes  int64         `json:"size_bytes,omitempty"`
	CreatedAt  time.Time     `json:"created_at"`
	UpdatedAt  time.Time     `json:"updated_at"`
	ExpiresAt  time.Time     `json:"expires_at"`
	TTL        time.Duration `json:"-"`
}

type responseStateConfig struct {
	mu     sync.RWMutex
	cipher ResponseStateCipher
	limits ResponseStateLimits
}

var responseStateConfigs sync.Map // *Store -> *responseStateConfig

func responseStateConfigFor(s *Store) *responseStateConfig {
	if s == nil {
		return nil
	}
	if value, ok := responseStateConfigs.Load(s); ok {
		return value.(*responseStateConfig)
	}
	config := &responseStateConfig{limits: (ResponseStateLimits{}).normalized()}
	actual, _ := responseStateConfigs.LoadOrStore(s, config)
	return actual.(*responseStateConfig)
}

func forgetResponseStateConfig(s *Store) {
	if s != nil {
		responseStateConfigs.Delete(s)
	}
}

func (c *responseStateConfig) get() (ResponseStateCipher, ResponseStateLimits) {
	if c == nil {
		return nil, (ResponseStateLimits{}).normalized()
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cipher, c.limits.normalized()
}

// SetResponseStateCipher installs the caller-supplied encryption boundary.
// Passing nil clears the explicit cipher; a store opened with an external key
// ring still falls back to that key ring.
func (s *Store) SetResponseStateCipher(cipher ResponseStateCipher) {
	if config := responseStateConfigFor(s); config != nil {
		config.mu.Lock()
		config.cipher = cipher
		config.mu.Unlock()
	}
}

// SetResponseStateLimits updates the per-store size and TTL bounds.
func (s *Store) SetResponseStateLimits(limits ResponseStateLimits) error {
	if err := limits.validate(); err != nil {
		return err
	}
	if config := responseStateConfigFor(s); config != nil {
		config.mu.Lock()
		config.limits = limits.normalized()
		config.mu.Unlock()
	}
	return nil
}

// ConfigureResponseState installs both the cipher and limits atomically.
func (s *Store) ConfigureResponseState(cipher ResponseStateCipher, limits ResponseStateLimits) error {
	if err := limits.validate(); err != nil {
		return err
	}
	if config := responseStateConfigFor(s); config != nil {
		config.mu.Lock()
		config.cipher = cipher
		config.limits = limits.normalized()
		config.mu.Unlock()
	}
	return nil
}

// ResponseStateLimits returns the effective limits for this store.
func (s *Store) ResponseStateLimits() ResponseStateLimits {
	if config := responseStateConfigFor(s); config != nil {
		_, limits := config.get()
		return limits
	}
	return (ResponseStateLimits{}).normalized()
}

func (s *Store) responseStateCipher() ResponseStateCipher {
	if config := responseStateConfigFor(s); config != nil {
		cipher, _ := config.get()
		if cipher != nil {
			return cipher
		}
	}
	if s != nil && s.secrets != nil {
		return s.secrets
	}
	return nil
}

// ResponseStatePurpose returns the purpose string bound into the ciphertext
// AAD. Length prefixes prevent collisions between IDs containing separators.
func ResponseStatePurpose(apiKeyID, sessionID, responseID string) string {
	apiKeyID = strings.TrimSpace(apiKeyID)
	sessionID = strings.TrimSpace(sessionID)
	responseID = strings.TrimSpace(responseID)
	return fmt.Sprintf("response-state:%d:%s:%d:%s:%d:%s", len(apiKeyID), apiKeyID, len(sessionID), sessionID, len(responseID), responseID)
}

func normalizeResponseStateIDs(apiKeyID, sessionID, responseID string) (string, string, string, error) {
	apiKeyID = strings.TrimSpace(apiKeyID)
	sessionID = strings.TrimSpace(sessionID)
	responseID = strings.TrimSpace(responseID)
	if apiKeyID == "" || sessionID == "" || responseID == "" {
		return "", "", "", fmt.Errorf("%w: api_key_id, session_id and response_id must be non-empty", ErrInvalidResponseStateScope)
	}
	return apiKeyID, sessionID, responseID, nil
}

// PutResponseState encrypts the opaque payload with the injected cipher and
// persists it under (api_key_id, session_id, response_id). Plaintext is never
// written to SQLite.
func (s *Store) PutResponseState(ctx context.Context, state ResponseState) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("sqlite store unavailable")
	}
	apiKeyID, sessionID, responseID, err := normalizeResponseStateIDs(state.APIKeyID, state.SessionID, state.ResponseID)
	if err != nil {
		return err
	}
	cipher := s.responseStateCipher()
	if cipher == nil {
		return ErrResponseStateCipherUnavailable
	}
	purpose := ResponseStatePurpose(apiKeyID, sessionID, responseID)
	sealed, err := cipher.Seal(purpose, state.Payload)
	if err != nil {
		return fmt.Errorf("seal response state: %w", err)
	}
	state.APIKeyID, state.SessionID, state.ResponseID = apiKeyID, sessionID, responseID
	state.Ciphertext = []byte(sealed)
	state.Payload = nil
	return s.putResponseStateCiphertext(ctx, state)
}

// SaveResponseState is an alias for PutResponseState.
func (s *Store) SaveResponseState(ctx context.Context, state ResponseState) error {
	return s.PutResponseState(ctx, state)
}

// PutEncryptedResponseState stores ciphertext sealed by the caller. The caller
// is responsible for using ResponseStatePurpose as the AAD purpose when using
// an envelope cipher.
func (s *Store) PutEncryptedResponseState(ctx context.Context, state ResponseState) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("sqlite store unavailable")
	}
	apiKeyID, sessionID, responseID, err := normalizeResponseStateIDs(state.APIKeyID, state.SessionID, state.ResponseID)
	if err != nil {
		return err
	}
	if len(state.Ciphertext) == 0 {
		return fmt.Errorf("response state ciphertext required")
	}
	if cipher := s.responseStateCipher(); cipher != nil {
		if _, err := cipher.Open(ResponseStatePurpose(apiKeyID, sessionID, responseID), string(state.Ciphertext)); err != nil {
			return fmt.Errorf("verify caller response state ciphertext: %w", err)
		}
	}
	state.APIKeyID, state.SessionID, state.ResponseID = apiKeyID, sessionID, responseID
	state.Ciphertext = append([]byte(nil), state.Ciphertext...)
	state.Payload = nil
	return s.putResponseStateCiphertext(ctx, state)
}

func (s *Store) putResponseStateCiphertext(ctx context.Context, state ResponseState) error {
	_, limits := responseStateConfigFor(s).get()
	now := time.Now().UTC()
	if state.CreatedAt.IsZero() {
		state.CreatedAt = now
	} else {
		state.CreatedAt = state.CreatedAt.UTC()
	}
	if state.UpdatedAt.IsZero() {
		state.UpdatedAt = now
	} else {
		state.UpdatedAt = state.UpdatedAt.UTC()
	}
	expiresAt, err := responseStateExpiry(state, limits, now)
	if err != nil {
		return err
	}
	size := int64(len(state.Ciphertext))
	if size > limits.MaxBytes {
		return ErrResponseStateTooLarge
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin response state write: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM response_states WHERE expires_at <= ?`, formatTime(now)); err != nil {
		return fmt.Errorf("cleanup expired response states: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO response_states (
  api_key_id, session_id, response_id, ciphertext, size_bytes, created_at, updated_at, expires_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(api_key_id, session_id, response_id) DO UPDATE SET
  ciphertext = excluded.ciphertext,
  size_bytes = excluded.size_bytes,
  updated_at = excluded.updated_at,
  expires_at = excluded.expires_at`,
		state.APIKeyID, state.SessionID, state.ResponseID, state.Ciphertext, size,
		formatTime(state.CreatedAt), formatTime(state.UpdatedAt), formatTime(expiresAt)); err != nil {
		return fmt.Errorf("upsert response state: %w", err)
	}
	for {
		var (
			count int
			total int64
		)
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(size_bytes), 0) FROM response_states`).Scan(&count, &total); err != nil {
			return fmt.Errorf("measure response states: %w", err)
		}
		if count <= limits.MaxEntries && total <= limits.MaxBytes {
			break
		}
		var victimAPIKey, victimSession, victimResponse string
		err := tx.QueryRowContext(ctx, `
SELECT api_key_id, session_id, response_id FROM response_states
WHERE NOT (api_key_id = ? AND session_id = ? AND response_id = ?)
ORDER BY updated_at ASC, expires_at ASC, api_key_id ASC, session_id ASC, response_id ASC
LIMIT 1`, state.APIKeyID, state.SessionID, state.ResponseID).Scan(&victimAPIKey, &victimSession, &victimResponse)
		if errors.Is(err, sql.ErrNoRows) {
			// The newly written row is the only row left and was already
			// checked against MaxBytes above; it must remain stored.
			break
		}
		if err != nil {
			return fmt.Errorf("select response state eviction victim: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM response_states WHERE api_key_id = ? AND session_id = ? AND response_id = ?`,
			victimAPIKey, victimSession, victimResponse); err != nil {
			return fmt.Errorf("evict response state: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit response state write: %w", err)
	}
	return nil
}

func responseStateExpiry(state ResponseState, limits ResponseStateLimits, now time.Time) (time.Time, error) {
	maxTTL := limits.TTL
	if maxTTL <= 0 {
		maxTTL = DefaultResponseStateTTL
	}
	if state.TTL < 0 {
		return time.Time{}, fmt.Errorf("response state ttl must not be negative")
	}
	if !state.ExpiresAt.IsZero() {
		expires := state.ExpiresAt.UTC()
		if !expires.After(now) {
			return time.Time{}, ErrResponseStateExpired
		}
		if limit := now.Add(maxTTL); expires.After(limit) {
			expires = limit
		}
		return expires, nil
	}
	ttl := state.TTL
	if ttl <= 0 {
		ttl = maxTTL
	}
	if ttl > maxTTL {
		ttl = maxTTL
	}
	return now.Add(ttl), nil
}

// GetResponseState returns and decrypts one isolated state row. Expired rows
// are deleted and reported as not found.
func (s *Store) GetResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) (ResponseState, error) {
	if s == nil || s.db == nil {
		return ResponseState{}, fmt.Errorf("sqlite store unavailable")
	}
	apiKeyID, sessionID, responseID, err := normalizeResponseStateIDs(apiKeyID, sessionID, responseID)
	if err != nil {
		return ResponseState{}, err
	}
	state, err := s.getResponseStateRow(ctx, apiKeyID, sessionID, responseID)
	if err != nil {
		return ResponseState{}, err
	}
	cipher := s.responseStateCipher()
	if cipher == nil {
		return ResponseState{}, ErrResponseStateCipherUnavailable
	}
	plaintext, err := cipher.Open(ResponseStatePurpose(apiKeyID, sessionID, responseID), string(state.Ciphertext))
	if err != nil {
		return ResponseState{}, fmt.Errorf("open response state: %w", err)
	}
	state.Payload = plaintext
	return state, nil
}

// GetEncryptedResponseState returns the stored ciphertext without requiring a
// cipher on the store.
func (s *Store) GetEncryptedResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) (ResponseState, error) {
	if s == nil || s.db == nil {
		return ResponseState{}, fmt.Errorf("sqlite store unavailable")
	}
	apiKeyID, sessionID, responseID, err := normalizeResponseStateIDs(apiKeyID, sessionID, responseID)
	if err != nil {
		return ResponseState{}, err
	}
	return s.getResponseStateRow(ctx, apiKeyID, sessionID, responseID)
}

func (s *Store) getResponseStateRow(ctx context.Context, apiKeyID, sessionID, responseID string) (ResponseState, error) {
	if s == nil || s.db == nil {
		return ResponseState{}, fmt.Errorf("sqlite store unavailable")
	}
	var (
		state                     ResponseState
		ciphertext                []byte
		size                      int64
		created, updated, expires string
	)
	err := s.readHandle().QueryRowContext(ctx, `
SELECT api_key_id, session_id, response_id, ciphertext, size_bytes, created_at, updated_at, expires_at
FROM response_states WHERE api_key_id = ? AND session_id = ? AND response_id = ?`,
		apiKeyID, sessionID, responseID).Scan(
		&state.APIKeyID, &state.SessionID, &state.ResponseID, &ciphertext, &size, &created, &updated, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return ResponseState{}, ErrResponseStateNotFound
	}
	if err != nil {
		return ResponseState{}, fmt.Errorf("get response state: %w", err)
	}
	state.Ciphertext = append([]byte(nil), ciphertext...)
	state.SizeBytes = size
	state.CreatedAt = parseTime(created)
	state.UpdatedAt = parseTime(updated)
	state.ExpiresAt = parseTime(expires)
	if !state.ExpiresAt.IsZero() && !state.ExpiresAt.After(time.Now().UTC()) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM response_states WHERE api_key_id = ? AND session_id = ? AND response_id = ?`,
			apiKeyID, sessionID, responseID)
		return ResponseState{}, ErrResponseStateNotFound
	}
	return state, nil
}

// DeleteResponseState removes one exact isolated state row.
func (s *Store) DeleteResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("sqlite store unavailable")
	}
	apiKeyID, sessionID, responseID, err := normalizeResponseStateIDs(apiKeyID, sessionID, responseID)
	if err != nil {
		return false, err
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM response_states WHERE api_key_id = ? AND session_id = ? AND response_id = ?`,
		apiKeyID, sessionID, responseID)
	if err != nil {
		return false, fmt.Errorf("delete response state: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed > 0, nil
}

// RemoveResponseState is an alias for DeleteResponseState.
func (s *Store) RemoveResponseState(ctx context.Context, apiKeyID, sessionID, responseID string) (bool, error) {
	return s.DeleteResponseState(ctx, apiKeyID, sessionID, responseID)
}

// PurgeExpiredResponseStates removes all rows whose expires_at is at or before
// now. A zero now uses the current clock.
func (s *Store) PurgeExpiredResponseStates(ctx context.Context, now time.Time) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("sqlite store unavailable")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM response_states WHERE expires_at <= ?`, formatTime(now))
	if err != nil {
		return 0, fmt.Errorf("purge expired response states: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed, nil
}

// CleanupResponseStates is an alias for PurgeExpiredResponseStates.
func (s *Store) CleanupResponseStates(ctx context.Context, now time.Time) (int64, error) {
	return s.PurgeExpiredResponseStates(ctx, now)
}

// DeleteResponseStatesBySession deletes every response state belonging to one
// API-key/session pair, for conversation deletion.
func (s *Store) DeleteResponseStatesBySession(ctx context.Context, apiKeyID, sessionID string) (int64, error) {
	if s == nil || s.db == nil {
		return 0, fmt.Errorf("sqlite store unavailable")
	}
	apiKeyID = strings.TrimSpace(apiKeyID)
	sessionID = strings.TrimSpace(sessionID)
	if apiKeyID == "" || sessionID == "" {
		return 0, fmt.Errorf("%w: api_key_id and session_id must be non-empty for session deletion", ErrInvalidResponseStateScope)
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM response_states WHERE api_key_id = ? AND session_id = ?`, apiKeyID, sessionID)
	if err != nil {
		return 0, fmt.Errorf("delete response states by session: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed, nil
}
