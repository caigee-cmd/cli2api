package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// RequestLifecycleState is the durable lifecycle dimension of a request. It
// is an alias for string so callers can pass either these constants or the
// existing accounts.RequestStatus* values without conversion.
type RequestLifecycleState = string

const (
	RequestLifecycleStarted    RequestLifecycleState = "started"
	RequestLifecycleAttempting RequestLifecycleState = "attempting"
	RequestLifecycleStreaming  RequestLifecycleState = "streaming"
	RequestLifecycleTerminal   RequestLifecycleState = "terminal"

	// RequestStatusAttempting is the request_logs.status value used while an
	// upstream attempt is being selected or connected.
	RequestStatusAttempting = "attempting"
)

var (
	ErrInvalidRequestLifecycleState           = errors.New("invalid request lifecycle state")
	ErrRequestLifecycleTerminalRequiresFinish = errors.New("terminal request lifecycle requires FinishRequest")
)

// RequestLifecycle is the persisted lifecycle projection for one request.
// Status keeps the historical request_logs vocabulary (ok/error/...) while
// State is the monotonic started -> attempting -> streaming -> terminal state.
type RequestLifecycle struct {
	ID               string                `json:"id"`
	Status           string                `json:"status"`
	State            RequestLifecycleState `json:"state"`
	StateVersion     uint64                `json:"state_version"`
	CreatedAt        time.Time             `json:"created_at"`
	AttemptingAt     *time.Time            `json:"attempting_at,omitempty"`
	StreamingAt      *time.Time            `json:"streaming_at,omitempty"`
	FinishedAt       *time.Time            `json:"finished_at,omitempty"`
	LastTransitionAt time.Time             `json:"last_transition_at"`
}

// NormalizeRequestLifecycleState maps a status or state string onto the four
// durable lifecycle states. Unknown legacy values are treated as started so
// they remain upgradeable without failing startup.
func NormalizeRequestLifecycleState(value string) RequestLifecycleState {
	switch strings.TrimSpace(value) {
	case RequestLifecycleStarted:
		return RequestLifecycleStarted
	case RequestLifecycleAttempting:
		return RequestLifecycleAttempting
	case RequestLifecycleStreaming:
		return RequestLifecycleStreaming
	case RequestLifecycleTerminal, accounts.RequestStatusOK, accounts.RequestStatusError, accounts.RequestStatusIncomplete, accounts.RequestStatusCanceled:
		return RequestLifecycleTerminal
	default:
		return RequestLifecycleStarted
	}
}

func requestLifecycleStateForStatus(status string) RequestLifecycleState {
	return NormalizeRequestLifecycleState(status)
}

// RequestLifecycleRank returns the forward-only ordering used by the state
// machine. Terminal states share the highest rank.
func RequestLifecycleRank(value string) int {
	switch NormalizeRequestLifecycleState(value) {
	case RequestLifecycleStarted:
		return 1
	case RequestLifecycleAttempting:
		return 2
	case RequestLifecycleStreaming:
		return 3
	case RequestLifecycleTerminal:
		return 4
	default:
		return 0
	}
}

func knownRequestLifecycleState(value string) (RequestLifecycleState, bool) {
	switch strings.TrimSpace(value) {
	case RequestLifecycleStarted:
		return RequestLifecycleStarted, true
	case RequestLifecycleAttempting:
		return RequestLifecycleAttempting, true
	case RequestLifecycleStreaming:
		return RequestLifecycleStreaming, true
	case RequestLifecycleTerminal, accounts.RequestStatusOK, accounts.RequestStatusError, accounts.RequestStatusIncomplete, accounts.RequestStatusCanceled:
		return RequestLifecycleTerminal, true
	default:
		return "", false
	}
}

// IsTerminalRequestStatus reports whether status is one of the terminal
// request_logs statuses (or the lifecycle terminal marker itself).
func IsTerminalRequestStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case accounts.RequestStatusOK, accounts.RequestStatusError, accounts.RequestStatusIncomplete, accounts.RequestStatusCanceled, RequestLifecycleTerminal:
		return true
	default:
		return false
	}
}

// IsValidRequestLifecycleState reports whether value is one of the four
// lifecycle states.
func IsValidRequestLifecycleState(value string) bool {
	switch strings.TrimSpace(value) {
	case RequestLifecycleStarted, RequestLifecycleAttempting, RequestLifecycleStreaming, RequestLifecycleTerminal:
		return true
	default:
		return false
	}
}

// IsValidRequestLifecycleTransition enforces the single-direction rule:
// started -> attempting -> streaming -> terminal. Skipping forward is allowed
// for compatibility with existing gateway paths; moving backward is not.
func IsValidRequestLifecycleTransition(from, to string) bool {
	fromState, fromOK := knownRequestLifecycleState(from)
	toState, toOK := knownRequestLifecycleState(to)
	if !fromOK || !toOK {
		return false
	}
	if fromState == RequestLifecycleTerminal {
		return false
	}
	if toState == RequestLifecycleTerminal {
		return true
	}
	return RequestLifecycleRank(toState) >= RequestLifecycleRank(fromState)
}

// StartRequest synchronously writes the minimal durable Start row. Repeated
// calls for the same request id are idempotent no-ops.
func (s *Store) StartRequest(ctx context.Context, log accounts.RequestLog) error {
	_, err := s.StartRequestIfAbsent(ctx, log)
	return err
}

// StartRequestIfAbsent is the boolean form used by the recorder when it needs
// to know whether this call actually created the row.
func (s *Store) StartRequestIfAbsent(ctx context.Context, log accounts.RequestLog) (bool, error) {
	if strings.TrimSpace(log.Status) == "" {
		log.Status = accounts.RequestStatusStarted
	}
	return s.InsertRequestLogIfAbsent(ctx, log)
}

// TransitionRequest advances an existing request to a non-terminal state.
// Terminal transitions must go through FinishRequest so the terminal status
// and diagnostics are supplied atomically. A backward or duplicate transition
// is a successful no-op.
func (s *Store) TransitionRequest(ctx context.Context, id string, state RequestLifecycleState, observedAt time.Time) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("request log id required")
	}
	state = strings.TrimSpace(state)
	if state == RequestLifecycleTerminal {
		return ErrRequestLifecycleTerminalRequiresFinish
	}
	if state != RequestLifecycleStarted && state != RequestLifecycleAttempting && state != RequestLifecycleStreaming {
		return ErrInvalidRequestLifecycleState
	}
	if observedAt.IsZero() {
		observedAt = time.Now().UTC()
	} else {
		observedAt = observedAt.UTC()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin request lifecycle transition: %w", err)
	}
	defer tx.Rollback()

	var (
		status, lifecycleState    string
		version                   int64
		attemptingAt, streamingAt sql.NullString
	)
	err = tx.QueryRowContext(ctx, `
SELECT status, lifecycle_state, lifecycle_version, attempting_at, streaming_at
FROM request_logs WHERE id = ?`, id).Scan(&status, &lifecycleState, &version, &attemptingAt, &streamingAt)
	if errors.Is(err, sql.ErrNoRows) {
		return accounts.ErrRequestLogNotFound
	}
	if err != nil {
		return fmt.Errorf("read request lifecycle: %w", err)
	}
	currentState := NormalizeRequestLifecycleState(lifecycleState)
	if strings.TrimSpace(lifecycleState) == "" {
		currentState = requestLifecycleStateForStatus(status)
	}
	if IsTerminalRequestStatus(status) || currentState == RequestLifecycleTerminal {
		return nil
	}
	currentRank := RequestLifecycleRank(currentState)
	targetRank := RequestLifecycleRank(state)
	if targetRank <= currentRank {
		return nil
	}
	attempting := attemptingAt
	if targetRank >= RequestLifecycleRank(RequestLifecycleAttempting) && !attempting.Valid {
		attempting = sql.NullString{String: formatTime(observedAt), Valid: true}
	}
	streaming := streamingAt
	if targetRank >= RequestLifecycleRank(RequestLifecycleStreaming) && !streaming.Valid {
		streaming = sql.NullString{String: formatTime(observedAt), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE request_logs SET
  status = ?,
  lifecycle_state = ?,
  lifecycle_version = ?,
  attempting_at = ?,
  streaming_at = ?,
  last_transition_at = ?
WHERE id = ?`, state, state, version+1, nullStringValue(attempting), nullStringValue(streaming), formatTime(observedAt), id); err != nil {
		return fmt.Errorf("transition request lifecycle: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit request lifecycle transition: %w", err)
	}
	return nil
}

// AdvanceRequestLifecycle is a descriptive alias for TransitionRequest.
func (s *Store) AdvanceRequestLifecycle(ctx context.Context, id string, state RequestLifecycleState, observedAt time.Time) error {
	return s.TransitionRequest(ctx, id, state, observedAt)
}

// FinishRequest is the idempotent terminal UPSERT. It creates a terminal row
// when Finish wins the race with Start, advances an open row monotonically,
// and never overwrites an already-terminal row. Passing an empty status means
// the request completed successfully.
func (s *Store) FinishRequest(ctx context.Context, log accounts.RequestLog) error {
	_, err := s.FinishRequestMonotonic(ctx, log)
	return err
}

// FinishRequestMonotonic is the boolean form of FinishRequest.
func (s *Store) FinishRequestMonotonic(ctx context.Context, log accounts.RequestLog) (bool, error) {
	if strings.TrimSpace(log.Status) == "" {
		log.Status = accounts.RequestStatusOK
	}
	if strings.TrimSpace(log.Status) == RequestLifecycleTerminal {
		log.Status = accounts.RequestStatusIncomplete
	}
	if IsTerminalRequestStatus(log.Status) && (log.FinishedAt == nil || log.FinishedAt.IsZero()) {
		now := time.Now().UTC()
		log.FinishedAt = &now
	}
	return s.upsertRequestLogLifecycle(ctx, log, false)
}

// UpdateRequestLogMonotonic requires the row to exist and applies the same
// forward-only terminal-priority rules as FinishRequest. It is the method the
// asynchronous recorder uses for both non-terminal updates and Finish.
func (s *Store) UpdateRequestLogMonotonic(ctx context.Context, log accounts.RequestLog) (bool, error) {
	if strings.TrimSpace(log.Status) == "" {
		log.Status = accounts.RequestStatusStarted
	}
	if strings.TrimSpace(log.Status) == RequestLifecycleTerminal {
		log.Status = accounts.RequestStatusIncomplete
	}
	if IsTerminalRequestStatus(log.Status) && (log.FinishedAt == nil || log.FinishedAt.IsZero()) {
		now := time.Now().UTC()
		log.FinishedAt = &now
	}
	return s.upsertRequestLogLifecycle(ctx, log, true)
}

var requestLogUpsertSQL = `
INSERT INTO request_logs (
  id, created_at, finished_at, stream, status, requested_model, mapped_model, requested_reasoning, resolved_reasoning,
  account_id, api_key_id, provider, routing,
  prompt_tokens, completion_tokens, cache_read_tokens, cache_write_tokens, usage_source, credits,
  latency_ms, ttfb_ms, parse_ms, upstream_start_ms, error_kind, error_code, error_message,
  attempt_count, message_count, empty_message_indexes, message_roles,
  lifecycle_state, lifecycle_version, attempting_at, streaming_at, last_transition_at
) VALUES (` + requestLogUpsertPlaceholders + `)
ON CONFLICT(id) DO UPDATE SET
  finished_at = COALESCE(excluded.finished_at, request_logs.finished_at),
  status = excluded.status,
  requested_model = excluded.requested_model,
  mapped_model = excluded.mapped_model,
  requested_reasoning = excluded.requested_reasoning,
  resolved_reasoning = excluded.resolved_reasoning,
  account_id = excluded.account_id,
  api_key_id = COALESCE(NULLIF(excluded.api_key_id, ''), request_logs.api_key_id),
  provider = excluded.provider,
  routing = excluded.routing,
  prompt_tokens = excluded.prompt_tokens,
  completion_tokens = excluded.completion_tokens,
  cache_read_tokens = excluded.cache_read_tokens,
  cache_write_tokens = excluded.cache_write_tokens,
  usage_source = excluded.usage_source,
  credits = excluded.credits,
  latency_ms = excluded.latency_ms,
  ttfb_ms = excluded.ttfb_ms,
  parse_ms = COALESCE(excluded.parse_ms, request_logs.parse_ms),
  upstream_start_ms = COALESCE(excluded.upstream_start_ms, request_logs.upstream_start_ms),
  error_kind = excluded.error_kind,
  error_code = excluded.error_code,
  error_message = excluded.error_message,
  attempt_count = excluded.attempt_count,
  message_count = excluded.message_count,
  empty_message_indexes = excluded.empty_message_indexes,
  message_roles = excluded.message_roles,
  lifecycle_state = excluded.lifecycle_state,
  lifecycle_version = request_logs.lifecycle_version + CASE
    WHEN excluded.lifecycle_state <> request_logs.lifecycle_state THEN 1 ELSE 0 END,
  attempting_at = COALESCE(request_logs.attempting_at, excluded.attempting_at),
  streaming_at = COALESCE(request_logs.streaming_at, excluded.streaming_at),
  last_transition_at = CASE
    WHEN excluded.lifecycle_state <> request_logs.lifecycle_state THEN excluded.last_transition_at
    ELSE request_logs.last_transition_at END
WHERE request_logs.status NOT IN ('ok', 'error', 'incomplete', 'canceled', 'terminal')
  AND request_logs.lifecycle_state <> 'terminal'
  AND (
    CASE request_logs.status
      WHEN 'started' THEN 1
      WHEN 'attempting' THEN 2
      WHEN 'streaming' THEN 3
      WHEN 'ok' THEN 4
      WHEN 'error' THEN 4
      WHEN 'incomplete' THEN 4
      WHEN 'canceled' THEN 4
      WHEN 'terminal' THEN 4
      ELSE 1
    END
    <=
    CASE excluded.status
      WHEN 'started' THEN 1
      WHEN 'attempting' THEN 2
      WHEN 'streaming' THEN 3
      WHEN 'ok' THEN 4
      WHEN 'error' THEN 4
      WHEN 'incomplete' THEN 4
      WHEN 'canceled' THEN 4
      WHEN 'terminal' THEN 4
      ELSE 1
    END
  )`

var requestLogUpsertPlaceholders = strings.TrimSuffix(strings.Repeat("?, ", 35), ", ")

func (s *Store) upsertRequestLogLifecycle(ctx context.Context, log accounts.RequestLog, requireExisting bool) (bool, error) {
	log.ID = strings.TrimSpace(log.ID)
	if log.ID == "" {
		return false, fmt.Errorf("request log id required")
	}
	log.Status = strings.TrimSpace(log.Status)
	if log.Status == "" {
		log.Status = accounts.RequestStatusStarted
	}
	if log.CreatedAt.IsZero() {
		log.CreatedAt = time.Now().UTC()
	} else {
		log.CreatedAt = log.CreatedAt.UTC()
	}
	state := requestLifecycleStateForStatus(log.Status)
	terminal := IsTerminalRequestStatus(log.Status)
	now := time.Now().UTC()
	observed := now
	hasFinished := log.FinishedAt != nil && !log.FinishedAt.IsZero()
	if terminal && hasFinished {
		observed = log.FinishedAt.UTC()
	}
	var finished any
	if terminal && hasFinished {
		finished = formatTime(*log.FinishedAt)
	} else if terminal {
		finished = formatTime(now)
	}
	var attemptingAt, streamingAt any
	switch state {
	case RequestLifecycleAttempting:
		attemptingAt = formatTime(observed)
	case RequestLifecycleStreaming:
		attemptingAt = formatTime(observed)
		streamingAt = formatTime(observed)
	case RequestLifecycleTerminal:
		if hasFinished {
			// A Finish may skip intermediate transitions. Seed the historical
			// timestamps with finished_at so the persisted projection is
			// internally coherent while never overwriting an existing earlier
			// attempting_at/streaming_at (ON CONFLICT uses COALESCE).
			attemptingAt = formatTime(*log.FinishedAt)
			streamingAt = formatTime(*log.FinishedAt)
		}
	}
	args := []any{
		log.ID, formatTime(log.CreatedAt), finished, boolToInt(log.Stream), log.Status,
		log.RequestedModel, log.MappedModel, strings.TrimSpace(log.RequestedReasoning), strings.TrimSpace(log.ResolvedReasoning),
		nullIfEmpty(log.AccountID), strings.TrimSpace(log.APIKeyID), strings.TrimSpace(log.Provider), strings.TrimSpace(log.Routing),
		nullableInt(log.PromptTokens), nullableInt(log.CompletionTokens), nullableInt(log.CacheReadTokens), nullableInt(log.CacheWriteTokens),
		log.UsageSource, nullableFloat(log.Credits), nullableInt(log.LatencyMs), nullableInt(log.TTFBMs),
		nullableInt(log.ParseMs), nullableInt(log.UpstreamStartMs), log.ErrorKind, log.ErrorCode, log.ErrorMessage,
		log.AttemptCount, log.MessageCount, encodeIntSlice(log.EmptyMessageIndexes), encodeStringSlice(log.MessageRoles),
		state, int64(1), attemptingAt, streamingAt, formatTime(observed),
	}
	if requireExisting {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return false, fmt.Errorf("begin request log update: %w", err)
		}
		defer tx.Rollback()
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM request_logs WHERE id = ?`, log.ID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return false, accounts.ErrRequestLogNotFound
		}
		if err != nil {
			return false, fmt.Errorf("check request log existence: %w", err)
		}
		result, err := tx.ExecContext(ctx, requestLogUpsertSQL, args...)
		if err != nil {
			return false, fmt.Errorf("update request log: %w", err)
		}
		changed, _ := result.RowsAffected()
		if err := tx.Commit(); err != nil {
			return false, fmt.Errorf("commit request log update: %w", err)
		}
		return changed > 0, nil
	}
	result, err := s.db.ExecContext(ctx, requestLogUpsertSQL, args...)
	if err != nil {
		return false, fmt.Errorf("upsert request log: %w", err)
	}
	changed, _ := result.RowsAffected()
	return changed > 0, nil
}

func nullStringValue(value sql.NullString) any {
	if !value.Valid {
		return nil
	}
	return value.String
}

// GetRequestLifecycle returns the lifecycle projection for one request id.
func (s *Store) GetRequestLifecycle(ctx context.Context, id string) (RequestLifecycle, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return RequestLifecycle{}, fmt.Errorf("request log id required")
	}
	var (
		item                                  RequestLifecycle
		created                               string
		finished, attempting, streaming, last sql.NullString
		version                               sql.NullInt64
	)
	err := s.readHandle().QueryRowContext(ctx, `
SELECT id, status, lifecycle_state, lifecycle_version, created_at, finished_at, attempting_at, streaming_at, last_transition_at
FROM request_logs WHERE id = ?`, id).Scan(&item.ID, &item.Status, &item.State, &version, &created, &finished, &attempting, &streaming, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return RequestLifecycle{}, accounts.ErrRequestLogNotFound
	}
	if err != nil {
		return RequestLifecycle{}, fmt.Errorf("get request lifecycle: %w", err)
	}
	item.CreatedAt = parseTime(created)
	if strings.TrimSpace(item.State) == "" {
		item.State = requestLifecycleStateForStatus(item.Status)
	} else {
		item.State = NormalizeRequestLifecycleState(item.State)
	}
	if version.Valid && version.Int64 > 0 {
		item.StateVersion = uint64(version.Int64)
	}
	if finished.Valid && finished.String != "" {
		parsed := parseTime(finished.String)
		item.FinishedAt = &parsed
	}
	if attempting.Valid && attempting.String != "" {
		parsed := parseTime(attempting.String)
		item.AttemptingAt = &parsed
	}
	if streaming.Valid && streaming.String != "" {
		parsed := parseTime(streaming.String)
		item.StreamingAt = &parsed
	}
	if last.Valid && last.String != "" {
		item.LastTransitionAt = parseTime(last.String)
	} else if item.FinishedAt != nil {
		item.LastTransitionAt = *item.FinishedAt
	} else {
		item.LastTransitionAt = item.CreatedAt
	}
	return item, nil
}
