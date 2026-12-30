package logs

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// Request-log retention runs in two stages, because a single age-based DELETE
// destroys the only copy of the usage history: request_logs is not just the
// detail log, it is also the table every aggregate reads (usage page, cost
// panel, traffic chart). Dropping a row at 7 days therefore erases the totals
// for that day too, and no rollup table exists to reconstruct them.
//
// Stage one keeps the row and clears the bulky detail: the child tables are
// deleted and the columns only the log-detail view needs are blanked. Every
// aggregate column (status, tokens, credits, latency, model, account, key,
// provider) survives, so the usage numbers stay exact rather than
// approximated, and the hourly purge keeps the file from growing forever.
//
// Stage two deletes the row once it is older than the (much longer) totals
// window, which is what CLI2API_LOG_TOTALS_RETENTION_DAYS governs.
const (
	defaultRetentionDays = 7
	defaultMaxLogRows    = 20_000
	// defaultTotalsRetentionDays is the fallback for the stage-two window. It
	// is deliberately far longer than the detail window: the aggregates are
	// cheap to keep (no child rows, ~200 bytes a row) and impossible to
	// recover once deleted.
	defaultTotalsRetentionDays = 730
	retentionDaysEnv           = "CLI2API_LOG_RETENTION_DAYS"
	maxLogRowsEnv              = "CLI2API_LOG_MAX_ROWS"
	totalsRetentionDaysEnv     = "CLI2API_LOG_TOTALS_RETENTION_DAYS"
	// defaultStateEventRetentionDays bounds the account state-event ledger.
	// It is deliberately far shorter than the totals window: every row carries a
	// full account snapshot (~15 KB, dominated by the model catalog), while the
	// runtime only reads the newest event per entity, which pruning always retains
	// as the version fence. Reusing the totals window grows the database without
	// bound because nothing in that ledger is a reconstructible aggregate.
	defaultStateEventRetentionDays = 3
	stateEventRetentionDaysEnv     = "CLI2API_STATE_EVENT_RETENTION_DAYS"
	// defaultStateEventMaxPerEntity bounds the ledger by size rather than
	// only by age. Only the newest event per entity is read back, so a small
	// history is enough for diagnosis and the table size stays predictable
	// however often observations arrive.
	defaultStateEventMaxPerEntity = 20
	stateEventMaxPerEntityEnv     = "CLI2API_STATE_EVENT_MAX_PER_ENTITY"
)

// RetentionDays is how long request logs are kept; 0 or an invalid value falls
// back to the default.
func RetentionDays() int {
	if v := strings.TrimSpace(os.Getenv(retentionDaysEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultRetentionDays
}

// MaxLogRows caps how many rows still carry detail, independently of the age
// window, so a burst of traffic cannot grow the SQLite file without bound.
// Totals-only rows are not counted: they are a couple hundred bytes each and
// their count is already bounded by TotalsRetentionDays.
func MaxLogRows() int {
	if v := strings.TrimSpace(os.Getenv(maxLogRowsEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultMaxLogRows
}

// TotalsRetentionDays is how long the aggregate-only rows survive after their
// detail has been cleared. It must be at least RetentionDays; a smaller value
// falls back so a misconfiguration cannot delete totals before their detail.
func TotalsRetentionDays() int {
	days := defaultTotalsRetentionDays
	if v := strings.TrimSpace(os.Getenv(totalsRetentionDaysEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			days = n
		}
	}
	if detail := RetentionDays(); days < detail {
		return detail
	}
	return days
}

// StateEventRetentionDays is how long account state events are kept; 0 or an
// invalid value falls back to the default. Pruning always retains the newest
// event per entity, so a short window never removes a version fence.
func StateEventRetentionDays() int {
	if v := strings.TrimSpace(os.Getenv(stateEventRetentionDaysEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return defaultStateEventRetentionDays
}

// StateEventMaxPerEntity caps how many account state events are retained for
// each entity; 0 or an invalid value falls back to the default, and 0 disables
// the cap only when it is explicitly configured. The newest event per entity is
// always retained.
func StateEventMaxPerEntity() int {
	if v := strings.TrimSpace(os.Getenv(stateEventMaxPerEntityEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return defaultStateEventMaxPerEntity
}

// RequestPersister is the write surface the recorder actually uses.
// Query methods stay off this interface so a later store package can
// satisfy logs without logs depending on the concrete SQLite type.
type RequestPersister interface {
	InsertRequestLog(ctx context.Context, log accounts.RequestLog) error
	UpdateRequestLog(ctx context.Context, log accounts.RequestLog) error
	InsertRequestAttempt(ctx context.Context, attempt accounts.RequestAttempt) error
	InsertRequestStreamDiagnostic(ctx context.Context, diagnostic accounts.RequestStreamDiagnostic) error
	InsertRequestUsageDetail(ctx context.Context, detail accounts.RequestUsageDetail) error
	// PurgeRequestLogs deletes rows outside the totals-retention window and
	// reduces excess live-detail rows to totals. It returns the number of rows
	// deleted or expired.
	PurgeRequestLogs(ctx context.Context, olderThan time.Duration, maxRows int) (int64, error)
	// ExpireRequestLogDetail clears the child rows and the detail-only columns
	// of logs older than the detail window, keeping every column the usage
	// aggregates read. Returns how many logs were reduced to totals.
	ExpireRequestLogDetail(ctx context.Context, olderThan time.Duration) (int64, error)
}

// RequestQuery is the console/HTTP read surface. The recorder never
// calls these methods; console handlers reach them through Store() when the
// injected value also implements RequestStore.
type RequestQuery interface {
	ClearRequestLogs(ctx context.Context) (int64, error)
	ListRequestLogs(ctx context.Context, filter accounts.RequestLogFilter) (accounts.RequestLogList, error)
	GetRequestLog(ctx context.Context, id string) (accounts.RequestLog, error)
	SummarizeRequestLogs(ctx context.Context, from, to time.Time) (accounts.RequestStats, error)
	SummarizeRequestLogsWith(ctx context.Context, opts accounts.RequestStatsOptions) (accounts.RequestStats, error)
	SummarizeRequestUsage(ctx context.Context, from, to time.Time, apiKeyID string) (accounts.RequestUsage, error)
	SummarizeModelCosts(ctx context.Context, from, to time.Time, apiKeyID string) ([]accounts.CostUsageRow, error)
}

// RequestStore is the union the SQLite store already implements. It keeps
// query handlers on the same injected dependency as the recorder.
type RequestStore interface {
	RequestPersister
	RequestQuery
}

type StatsQuery struct {
	Hours int
	From  *time.Time
	To    *time.Time
	// Dims limits which grouped lists are computed (model/account/provider);
	// empty means all. Limit caps each list (0 = overview default).
	Dims  []string
	Limit int
	// APIKeyID narrows the whole aggregate to one console API key; empty means
	// every key. It is part of the stats/usage cache key.
	APIKeyID string
}

// RecentCompletion is a terminal request finish noticed since the last
// DrainRecentCompletions call. /api/live drains these so Overview can route
// busy→idle fly-outs to Done vs Failed without inventing a parallel stream.
type RecentCompletion struct {
	RequestID string
	AccountID string
	Status    string
	At        time.Time
}

// OpenRequest is an in-memory handle for /api/live waiting-queue projection.
// Same telemetry plane as RecentCompletion (RequestRecorder), not a second
// control plane. Status reuses accounts.RequestStatus* only — typically
// RequestStatusStarted from Prepare/Logs.Start until a terminal Finish.
// AccountID empty ⇒ still selecting (pre-Acquire); set by BindAccount on
// Pool.Acquire; cleared by UnbindAccount on Release; entry removed on
// terminal Finish. SelectingRequests may still project a bound request as
// selecting until selectingMinDwell after StartedAt (display-only), keeping
// AccountID so the UI can hand off queue→slot.
type OpenRequest struct {
	ID             string
	RequestedModel string
	AccountID      string
	Status         string
	StartedAt      time.Time
	// BoundAt is when BindAccount attached the pool slot (elapsed-in-cell).
	// Zero while unbound; cleared on UnbindAccount.
	BoundAt time.Time
	// UpstreamAt is the first provider attempt observed for this request. It
	// records receipt-to-upstream latency once; failovers do not move it.
	UpstreamAt time.Time
}

// RequestRecorder keeps request-log state in memory until the store confirms
// it. Start and the first terminal Finish are never dropped because of
// backpressure: they stay pending until accepted. Non-terminal request updates
// are coalesced per request ID, while attempt/diagnostic/usage details use a
// bounded auxiliary queue whose only loss mode is explicitly auxiliary detail.
type RequestRecorder struct {
	store RequestPersister

	pendingMu sync.Mutex
	pending   map[string]*pendingRequest
	// attempts is a keyed pending set, not a lossy channel: an attempt is the
	// only record that a provider actually saw a request. It must survive
	// diagnostic/usage backpressure and is retried independently.
	attempts     map[string]pendingAttempt
	attemptOrder []string
	failures     []PersistFailure
	// retryBacklog retains durable Start/terminal states that exhausted the
	// bounded in-loop retry budget or arrived after Close. It is a bounded,
	// keyed set (not a lossy channel) so a transiently unavailable store can
	// recover the record on a later maintenance tick; when full, terminal
	// states evict older non-terminal entries and every eviction is reported
	// as a structured PersistFailure.
	retryBacklog     map[string]*pendingRequest
	retryOrder       []string
	droppedAuxiliary uint64
	droppedAttempts  uint64
	flushTimeouts    uint64
	wake             chan struct{}
	extra            chan logTask
	closed           bool
	stop             chan struct{}
	stopOnce         sync.Once

	done        chan struct{}
	closeCtx    context.Context
	closeCancel context.CancelFunc

	statsCache summaryCache[accounts.RequestStats]
	usageCache summaryCache[accounts.RequestUsage]
	rateOnce   sync.Once
	rate       *RateCounter
	recentMu   sync.Mutex
	recent     []RecentCompletion
	openMu     sync.Mutex
	open       map[string]*OpenRequest
}

type pendingRequest struct {
	start         accounts.RequestLog
	startPending  bool
	latest        accounts.RequestLog
	latestPending bool
	terminal      bool
	startVersion  uint64
	latestVersion uint64
	retries       int
	retryAt       time.Time
}

func (p *pendingRequest) retriesMaxed() bool {
	return p.retries >= maxPersistRetries
}

type pendingAttempt struct {
	attempt accounts.RequestAttempt
	retries int
	retryAt time.Time
}

// PersistFailure is the structured terminal diagnostic for a record that could
// not be persisted after the bounded retry budget. Callers can expose this
// through metrics/diagnostics without scraping the process log.
type PersistFailure struct {
	Kind      string
	ID        string
	RequestID string
	Attempts  int
	Err       error
	At        time.Time
}

const (
	defaultCloseTimeout = 15 * time.Second
	// auxiliaryQueueSize bounds attempt/diagnostic/usage writes independently
	// of the request row itself. These rows are valuable evidence but are not
	// the only proof a request existed, so a saturated queue may drop them
	// rather than block the stream path.
	auxiliaryQueueSize = 1024
	// maxPersistRetries is finite so a permanently failing store cannot keep
	// the worker or Close pinned forever. On exhaustion the durable state moves
	// to retryBacklog and a structured PersistFailure is recorded.
	maxPersistRetries = 8
	// maxPersistRetryDelay caps the per-entry backoff between retries.
	maxPersistRetryDelay = time.Second
	// persistRetryTick caps the shutdown wait for a deferred retry, so late
	// Finish calls arriving after Close are picked up promptly.
	persistRetryTick = 100 * time.Millisecond
	// maxPersistBacklog bounds the durable retry/closed-write backlog. Durable
	// Start/terminal states are never dropped silently: overflow evicts the
	// oldest non-terminal entry first, or the oldest entry otherwise, and
	// always records a structured PersistFailure for what was evicted.
	maxPersistBacklog = 1024
	// staleRequestScanInterval is the periodic reconcile cadence for abandoned
	// request rows. Retention remains on its caller-supplied hourly cadence.
	staleRequestScanInterval = time.Minute
	// StaleRequestThreshold is shared by startup reconciliation and maintenance.
	// Recent requests may belong to another process during a rolling restart.
	StaleRequestThreshold = 6 * time.Hour
)

type logTask struct {
	label string
	fn    func(context.Context) error
}

// requestLogWriter is the optional stronger persistence contract. Store
// implements it with INSERT OR IGNORE and a monotonic UPDATE that refuses to
// move a terminal row back to an open state. Stub stores in tests may only
// implement RequestPersister; the recorder then uses the legacy calls.
type requestLogWriter interface {
	InsertRequestLogIfAbsent(ctx context.Context, log accounts.RequestLog) (bool, error)
	UpdateRequestLogMonotonic(ctx context.Context, log accounts.RequestLog) (bool, error)
}

func NewRequestRecorder(store RequestPersister) *RequestRecorder {
	closeCtx, closeCancel := context.WithCancel(context.Background())
	recorder := &RequestRecorder{
		store:        store,
		pending:      make(map[string]*pendingRequest),
		retryBacklog: make(map[string]*pendingRequest),
		attempts:     make(map[string]pendingAttempt),
		wake:         make(chan struct{}, 1),
		stop:         make(chan struct{}),
		extra:        make(chan logTask, auxiliaryQueueSize),
		done:         make(chan struct{}),
		closeCtx:     closeCtx,
		closeCancel:  closeCancel,
	}
	go recorder.loop()
	return recorder
}

func (r *RequestRecorder) loop() {
	defer close(r.done)
	defer r.statsCache.workers.Wait()
	defer r.usageCache.workers.Wait()
	retryTimer := time.NewTimer(time.Hour)
	defer retryTimer.Stop()
	retryTimer.Stop()
	var retryC <-chan time.Time
	for {
		// Retry backoff is per-entry, so one failing row never blocks healthy
		// writes or pins Close. Arm the timer for the earliest retryAt; a
		// shorter new backoff re-arms it on the next iteration. When closed,
		// cap the wait so late Finish calls arriving after Close are picked up.
		delay := r.nextRetryDelay()
		r.pendingMu.Lock()
		closed := r.closed
		r.pendingMu.Unlock()
		if closed && delay > persistRetryTick {
			delay = persistRetryTick
		}
		if delay == 0 || retryC == nil {
			if retryC != nil && !retryTimer.Stop() {
				select {
				case <-retryTimer.C:
				default:
				}
			}
			retryTimer.Reset(delay)
			retryC = retryTimer.C
		}
		// Once shutdown's bounded context has expired, stop taking new queued
		// details and let drainShutdown account for everything still queued.
		if r.closeCtx.Err() != nil {
			r.pendingMu.Lock()
			closed := r.closed
			r.pendingMu.Unlock()
			if closed {
				r.drainShutdown()
				return
			}
		}
		select {
		case <-r.stop:
			r.drainShutdown()
			return
		case <-r.wake:
		case <-retryC:
			retryC = nil
		case task := <-r.extra:
			r.runTask(task)
		}
		r.drainRequests()
		r.drainAttempts()
		// drainAttempts may defer a transiently failing attempt. Re-arm the
		// single worker timer from the newly written retryAt so that deferred
		// work wakes without waiting for another event.
		if delay := r.nextRetryDelay(); delay != 0 {
			if retryC != nil && !retryTimer.Stop() {
				select {
				case <-retryTimer.C:
				default:
				}
			}
			if delay > persistRetryTick {
				delay = persistRetryTick
			}
			retryTimer.Reset(delay)
			retryC = retryTimer.C
		}
		r.pendingMu.Lock()
		closed = r.closed
		pending := len(r.pending) + len(r.retryBacklog) + len(r.attempts)
		r.pendingMu.Unlock()
		if closed {
			// Close owns the bounded shutdown drain. Anything that could not
			// be persisted in that single pass is parked in the recoverable
			// retry backlog by drainShutdown so Close never waits out the full
			// per-entry backoff against a permanently failing store.
			_ = pending
			r.drainShutdown()
			return
		}
	}
}

func (r *RequestRecorder) notify() {
	if r == nil {
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Close uses a bounded default timeout so a wedged store can never hang app
// shutdown. Use CloseContext to choose a different deadline.
func (r *RequestRecorder) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), defaultCloseTimeout)
	defer cancel()
	_ = r.CloseContext(ctx)
}

// CloseContext stops accepting writes and drains the pending request-log
// state. If ctx is cancelled first, the worker's store calls are cancelled so
// shutdown cannot hang forever on a wedged database.
func (r *RequestRecorder) CloseContext(ctx context.Context) error {
	if r == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.pendingMu.Lock()
	if !r.closed {
		r.closed = true
		r.statsCache.reset(true)
		r.usageCache.reset(true)
		r.stopOnce.Do(func() { close(r.stop) })
		r.notify()
	}
	r.pendingMu.Unlock()
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		r.pendingMu.Lock()
		r.flushTimeouts++
		pendingRequests := len(r.pending)
		pendingBacklog := len(r.retryBacklog)
		pendingAttempts := len(r.attempts)
		r.pendingMu.Unlock()
		pendingDetails := r.extraCount()
		logf("telemetry_flush_timeout pending_requests=%d pending_attempts=%d pending_details=%d",
			pendingRequests, pendingAttempts, pendingDetails)
		if pendingBacklog > 0 {
			logf("telemetry_flush_timeout retry_backlog=%d", pendingBacklog)
		}
		r.closeCancel()
		return ctx.Err()
	}
}

// drainShutdown flushes request rows, attempts, and already-queued auxiliary
// details until the queue is empty or the bounded close context is cancelled.
// Anything still queued after cancellation is explicitly counted as dropped.
func (r *RequestRecorder) drainShutdown() {
	defer r.closeCancel()
	defer r.parkRemainingForRecovery()
	// One bounded flush pass; a permanently failing store or cancelled close
	// context must never spin. Remaining durable states stay in retryBacklog
	// and are exposed through PersistFailures.
	if r.closeCtx.Err() == nil {
		r.drainRequests()
		r.drainAttempts()
	}
	for {
		if r.closeCtx.Err() != nil {
			for {
				select {
				case <-r.extra:
					r.pendingMu.Lock()
					r.droppedAuxiliary++
					r.pendingMu.Unlock()
				default:
					return
				}
			}
		}
		select {
		case task := <-r.extra:
			r.runTask(task)
			continue
		default:
			return
		}
	}
}

// parkRemainingForRecovery moves pending request rows into the durable retry
// backlog after shutdown's bounded pass. Without this handoff, a Finish that
// raced with Close and lost its single persistence attempt would remain in the
// in-memory pending map with no worker left to retry it.
func (r *RequestRecorder) parkRemainingForRecovery() {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	for id, state := range r.pending {
		if state != nil && (state.startPending || state.latestPending) {
			r.enqueueBacklogLocked(id, state)
		}
		delete(r.pending, id)
	}
	for _, state := range r.retryBacklog {
		state.retries = 0
		state.retryAt = time.Time{}
	}
}

// StartDurable is the synchronous durable ledger entry point. A production
// store completes the minimal Start row before Prepare returns; callers that
// only implement RequestPersister keep the compatibility Start path.
func (r *RequestRecorder) StartDurable(ctx context.Context, log accounts.RequestLog) error {
	if r == nil {
		return nil
	}
	id := strings.TrimSpace(log.ID)
	if id == "" {
		return fmt.Errorf("request log id required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if writer, ok := r.store.(interface {
		StartRequestIfAbsent(ctx context.Context, log accounts.RequestLog) (bool, error)
	}); ok {
		// Register the pending start before the synchronous write so a
		// concurrent Finish cannot be acknowledged before the Start row
		// exists. StartRequestIfAbsent is an INSERT OR IGNORE, so an
		// already-terminal row still wins.
		r.pendingMu.Lock()
		state := r.pending[id]
		if state == nil {
			state = &pendingRequest{}
			r.pending[id] = state
		}
		if state.start.ID == "" {
			state.start = log
			state.startPending = true
			state.startVersion++
		}
		r.pendingMu.Unlock()
		_, err := writer.StartRequestIfAbsent(ctx, log)
		if err != nil {
			// StartDurable is synchronous and Prepare aborts the request on
			// error, so no Finish will arrive for this ID. Keeping the pending
			// marker forever would leak one pending entry per failed start.
			// Clear only this start marker and surface a bounded diagnostic.
			r.clearPending(id, state, state.startVersion, true)
			r.recordFailure(PersistFailure{
				Kind: "start_durable", ID: id, Attempts: 1, Err: err, At: time.Now().UTC(),
			})
			return err
		}
		r.clearPending(id, state, state.startVersion, true)
		r.rateCounter().Add()
		r.noteOpen(log)
		return nil
	}
	if writer, ok := r.store.(interface {
		StartRequest(ctx context.Context, log accounts.RequestLog) error
	}); ok {
		if err := writer.StartRequest(ctx, log); err != nil {
			return err
		}
		r.rateCounter().Add()
		r.noteOpen(log)
		return nil
	}
	r.Start(log)
	return nil
}
func (r *RequestRecorder) Start(log accounts.RequestLog) {
	r.rateCounter().Add()
	r.noteOpen(log)
	id := strings.TrimSpace(log.ID)
	if id == "" {
		return
	}
	r.pendingMu.Lock()
	if r.closed {
		r.enqueueBacklogLocked(id, &pendingRequest{
			start: log, startPending: true, startVersion: 1,
		})
		r.pendingMu.Unlock()
		r.notify()
		return
	}
	state := r.pending[id]
	if state == nil {
		state = &pendingRequest{}
		r.pending[id] = state
	}
	if state.start.ID == "" {
		state.start = log
		state.startPending = true
		// The version belongs to the pending start write. Incrementing it on a
		// duplicate Start would invalidate an in-flight insert's acknowledgement
		// and leave startPending set forever.
		state.startVersion++
	} else if !state.terminal {
		// A duplicate Start for an already persisted row is a non-terminal
		// observation; coalesce it instead of attempting a conflicting insert.
		state.latest = log
		state.latestPending = true
		state.latestVersion++
	}
	r.pendingMu.Unlock()
	r.notify()
}

func (r *RequestRecorder) rateCounter() *RateCounter {
	if r == nil {
		return nil
	}
	r.rateOnce.Do(func() { r.rate = NewRateCounter() })
	return r.rate
}

// RecentRequests is the number of requests started in the last 60 seconds.
func (r *RequestRecorder) RecentRequests() int { return r.rateCounter().Count() }

func (r *RequestRecorder) Finish(log accounts.RequestLog) {
	if terminalRequestStatus(log.Status) && log.FinishedAt == nil {
		now := time.Now().UTC()
		log.FinishedAt = &now
	}
	r.noteCompletion(log)
	if terminalRequestStatus(log.Status) {
		r.clearOpen(log.ID)
	}
	id := strings.TrimSpace(log.ID)
	if id == "" {
		return
	}
	r.pendingMu.Lock()
	if r.closed {
		r.enqueueBacklogLocked(id, &pendingRequest{
			start: log, startPending: true, startVersion: 1,
			latest: log, latestPending: true, latestVersion: 1,
			terminal: terminalRequestStatus(log.Status),
		})
		r.pendingMu.Unlock()
		r.notify()
		return
	}
	state := r.pending[id]
	if state == nil {
		// Finish without a live pending start is the normal case once the
		// start row has already been acknowledged: clearPending removes the
		// entry between Start and Finish. It is also the Finish-before-Start
		// case. In both cases insert-if-absent *and* schedule an update, so an
		// existing started row is advanced to the terminal state rather than
		// being left open forever by an INSERT OR IGNORE no-op.
		state = &pendingRequest{}
		r.pending[id] = state
		state.start = log
		state.startPending = true
		state.startVersion++
		state.latest = log
		state.latestPending = true
		state.latestVersion++
		state.terminal = terminalRequestStatus(log.Status)
		r.pendingMu.Unlock()
		r.notify()
		return
	}
	if state.terminal {
		// First terminal state wins. Late streaming updates from bypassed
		// branches must not resurrect an open row or overwrite final usage.
		r.pendingMu.Unlock()
		return
	}
	if !state.retryAt.IsZero() && !state.retriesMaxed() {
		// A new observation may have arrived while an earlier failure was
		// backing off; retry it promptly instead of waiting out the old delay.
		state.retryAt = time.Time{}
	}
	state.latest = log
	state.latestPending = true
	state.latestVersion++
	if terminalRequestStatus(log.Status) {
		state.terminal = true
	}
	r.pendingMu.Unlock()
	r.notify()
}

// drain persists pending request states. A failed write is retried a bounded
// number of times; the pending state is retained so a later write (for example
// during Close) can still recover it, but the worker does not spin forever.
func (r *RequestRecorder) drainRequests() {
	r.drainRequestsWithContext(r.closeCtx)
}

func (r *RequestRecorder) drainRequestsWithContext(ctx context.Context) {
	writer, _ := r.store.(requestLogWriter)
	finisher, _ := r.store.(interface {
		FinishRequestMonotonic(context.Context, accounts.RequestLog) (bool, error)
	})
	// Track backlog entries that already failed during this drain pass so a
	// permanently wedged backlog item cannot block healthy pending rows behind
	// it. Without this skip, a poison backlog head causes drainRequests to
	// return early and Close to time out with unsaved requests.
	failedBacklog := make(map[string]bool)
	processed := 0
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		now := time.Now().UTC()
		r.pendingMu.Lock()
		var id string
		var state *pendingRequest
		// The durable backlog has priority: it holds states that already
		// exhausted their inline retry budget or arrived after Close.
		for len(failedBacklog) < len(r.retryOrder) {
			candidate := r.retryOrder[processed%len(r.retryOrder)]
			if pending := r.retryBacklog[candidate]; pending != nil && !failedBacklog[candidate] {
				id, state = candidate, r.retryBacklog[candidate]
				processed++
				break
			}
			processed++
		}
		if state == nil {
			// Prefer terminal states so completed requests reach a terminal
			// row with minimal latency under pressure.
			for key, candidate := range r.pending {
				if failedBacklog[key] || (!candidate.startPending && !candidate.latestPending) {
					continue
				}
				if candidate.terminal {
					id, state = key, candidate
					break
				}
			}
			if state == nil {
				for key, candidate := range r.pending {
					if failedBacklog[key] {
						continue
					}
					if candidate.startPending || candidate.latestPending {
						id, state = key, candidate
						break
					}
				}
			}
		}
		if state == nil {
			r.pendingMu.Unlock()
			return
		}
		start := state.start
		startPending := state.startPending
		startVersion := state.startVersion
		latest := state.latest
		latestPending := state.latestPending
		latestVersion := state.latestVersion
		retries := state.retries
		retryAt := state.retryAt
		backlog := r.retryBacklog[id] == state
		r.pendingMu.Unlock()
		if retries >= maxPersistRetries {
			// Hot-loop budget exhausted: this state is retained in retryBacklog
			// and only retried by explicit maintenance / Close recovery.
			failedBacklog[id] = true
			continue
		}
		if !backlog && now.Before(retryAt) {
			// Deferred after an inline failure; wait for the per-entry timer.
			failedBacklog[id] = true
			continue
		}

		var err error
		if finisher != nil && latestPending && terminalRequestStatus(latest.Status) {
			// Terminal priority supersedes any earlier non-terminal state for
			// the same request. One idempotent terminal UPSERT persists the row
			// even when the async start insert was still pending.
			_, err = finisher.FinishRequestMonotonic(ctx, latest)
			if err == nil {
				r.clearPending(id, state, latestVersion, false)
				r.clearPending(id, state, startVersion, true)
			}
		} else if startPending {
			if writer != nil {
				_, err = writer.InsertRequestLogIfAbsent(ctx, start)
			} else {
				err = r.store.InsertRequestLog(ctx, start)
			}
			if err == nil {
				r.clearPending(id, state, startVersion, true)
			}
		}
		if err != nil {
			retries++
			logf("persist request log %s (attempt %d/%d): %v", id, retries, maxPersistRetries, err)
			if retries >= maxPersistRetries {
				r.recordFailure(PersistFailure{Kind: "request", ID: id, Attempts: retries, Err: err, At: time.Now().UTC()})
				r.moveBacklog(id, state, retries, time.Time{}, err)
				r.notify()
				return
			}
			delay := time.Duration(retries) * 100 * time.Millisecond
			if delay > maxPersistRetryDelay {
				delay = maxPersistRetryDelay
			}
			// Defer this row without blocking other pending rows or Close.
			r.setRetry(id, state, retries, time.Now().UTC().Add(delay))
			failedBacklog[id] = true
			continue
		}
		if err == nil && latestPending {
			if writer != nil {
				_, err = writer.UpdateRequestLogMonotonic(ctx, latest)
				if errors.Is(err, accounts.ErrRequestLogNotFound) {
					// A Finish-before-Start row that was evicted by retention
					// is unrecoverable; do not spin on it.
					err = nil
				}
			} else {
				err = r.store.UpdateRequestLog(ctx, latest)
			}
			if err == nil {
				r.clearPending(id, state, latestVersion, false)
			}
		}
		if err != nil {
			// A record already in the retry backlog has finished its inline
			// retry budget. Do not retry it again in the tight worker loop;
			// it stays durably queued for a later maintenance tick or when
			// the store recovers, and its failure is already surfaced.
			if backlog {
				failedBacklog[id] = true
				continue
			}
			logf("persist request log %s (attempt %d/%d): %v", id, retries, maxPersistRetries, err)
			failedBacklog[id] = true
			continue
		}
	}
}

func (r *RequestRecorder) setRetry(id string, state *pendingRequest, retries int, retryAt time.Time) {
	r.pendingMu.Lock()
	if r.pending[id] == state || r.retryBacklog[id] == state {
		state.retries = retries
		state.retryAt = retryAt
	}
	r.pendingMu.Unlock()
}

// nextRetryDelay returns how long until the earliest deferred durable state is
// eligible for another attempt. Caller holds no lock.
func (r *RequestRecorder) nextRetryDelay() time.Duration {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	var earliest time.Time
	for _, state := range r.pending {
		if state.startPending || state.latestPending {
			if state.retryAt.IsZero() {
				return 0
			}
			if earliest.IsZero() || state.retryAt.Before(earliest) {
				earliest = state.retryAt
			}
		}
	}
	for _, state := range r.retryBacklog {
		if state.startPending || state.latestPending {
			if state.retryAt.IsZero() {
				return 0
			}
			if earliest.IsZero() || state.retryAt.Before(earliest) {
				earliest = state.retryAt
			}
		}
	}
	if earliest.IsZero() {
		return time.Hour
	}
	delay := time.Until(earliest)
	if delay < 0 {
		return 0
	}
	return delay
}

// moveBacklog transfers an exhausted pending state into the bounded durable
// retry backlog. Eviction from a full backlog is always reported as a
// structured failure, never silent.
func (r *RequestRecorder) moveBacklog(id string, state *pendingRequest, retries int, retryAt time.Time, cause error) {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	if r.pending[id] == state {
		delete(r.pending, id)
	}
	if existing := r.retryBacklog[id]; existing != nil && existing != state {
		if existing.startPending || existing.latestPending {
			state.start = existing.start
			state.startPending = state.startPending || existing.startPending
			state.startVersion = existing.startVersion
		}
		if existing.latestPending {
			state.latest = existing.latest
			state.latestPending = true
			state.latestVersion = existing.latestVersion
			state.terminal = state.terminal || existing.terminal
		}
		state.retries = max(state.retries, existing.retries)
		if existing.retryAt.Before(state.retryAt) || state.retryAt.IsZero() {
			state.retryAt = existing.retryAt
		}
	}
	state.retries = retries
	state.retryAt = retryAt
	if r.retryBacklog[id] == state {
		return
	}
	if existing := r.retryBacklog[id]; existing != nil {
		r.evictBacklogLocked(cause)
	}
	if len(r.retryOrder) >= maxPersistBacklog {
		r.evictBacklogLocked(cause)
	}
	r.retryOrder = append(r.retryOrder, id)
	r.retryBacklog[id] = state
}

// enqueueBacklogLocked stores a durable Start/Finish submitted after Close or
// on a full retry budget. Caller holds pendingMu.
func (r *RequestRecorder) enqueueBacklogLocked(id string, state *pendingRequest) {
	if existing := r.retryBacklog[id]; existing != nil {
		if existing.terminal && !state.terminal {
			return
		}
		if state.startPending {
			existing.start = state.start
			existing.startPending = true
			existing.startVersion++
		}
		if state.latestPending {
			existing.latest = state.latest
			existing.latestPending = true
			existing.latestVersion++
			existing.terminal = existing.terminal || state.terminal
			if state.terminal {
				// A terminal Finish arriving after Close supersedes a deferred
				// non-terminal state and must be attempted promptly.
				existing.retryAt = time.Time{}
				existing.retries = 0
			}
		}
		return
	}
	if len(r.retryOrder) >= maxPersistBacklog {
		r.evictBacklogLocked(errors.New("request recorder retry backlog full"))
	}
	r.retryOrder = append(r.retryOrder, id)
	r.retryBacklog[id] = state
}

// evictBacklogLocked drops the oldest non-terminal entry first, preserving
// terminal finishes whenever possible, and records a structured failure for
// whichever durable state could not be retained. Caller holds pendingMu.
func (r *RequestRecorder) evictBacklogLocked(cause error) {
	index := -1
	for i, id := range r.retryOrder {
		if state := r.retryBacklog[id]; state != nil && !state.terminal {
			index = i
			break
		}
	}
	if index < 0 && len(r.retryOrder) > 0 {
		index = 0
	}
	if index < 0 {
		return
	}
	id := r.retryOrder[index]
	state := r.retryBacklog[id]
	r.retryOrder = append(r.retryOrder[:index], r.retryOrder[index+1:]...)
	delete(r.retryBacklog, id)
	if state == nil {
		return
	}
	r.recordFailureLocked(PersistFailure{
		Kind: "request", ID: id, Attempts: state.retries, Err: cause, At: time.Now().UTC(),
	})
}

func (r *RequestRecorder) backlogCount() int {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	return len(r.retryBacklog)
}

// retryBacklogOnce makes one bounded persistence pass over the durable retry
// backlog. It runs from the maintenance loop so a transient store outage can
// heal without restarting the gateway.
func (r *RequestRecorder) retryBacklogOnce() {
	if r.backlogCount() == 0 {
		return
	}
	// One pass per maintenance tick: retry a bounded set of entries without
	// spinning on a permanently failing store.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	r.drainRequestsWithContext(ctx)
	r.pendingMu.Lock()
	for _, state := range r.retryBacklog {
		state.retries = 0
		state.retryAt = time.Time{}
	}
	r.pendingMu.Unlock()
	r.notify()
}

// drainAttempts persists the keyed attempt set independently of the auxiliary
// diagnostic/usage channel. A failed attempt is retained across retries and its
// terminal failure is recorded without blocking the request row.
func (r *RequestRecorder) drainAttempts() {
	now := time.Now().UTC()
	for {
		select {
		case <-r.closeCtx.Done():
			return
		default:
		}
		r.pendingMu.Lock()
		var attemptID string
		for _, id := range r.attemptOrder {
			if entry, ok := r.attempts[id]; ok && !now.Before(entry.retryAt) {
				attemptID = id
				break
			}
		}
		if attemptID == "" {
			for _, id := range r.attemptOrder {
				if _, ok := r.attempts[id]; !ok {
					r.attemptOrder = r.attemptOrder[1:]
					break
				}
			}
			r.pendingMu.Unlock()
			return
		}
		entry := r.attempts[attemptID]
		r.pendingMu.Unlock()
		attempt := entry.attempt
		err := r.store.InsertRequestAttempt(r.closeCtx, attempt)
		if err != nil {
			retries := entry.retries + 1
			logf("persist request attempt %s (attempt %d/%d): %v", attemptID, retries, maxPersistRetries, err)
			if retries >= maxPersistRetries {
				r.recordFailure(PersistFailure{
					Kind: "attempt", ID: attemptID, RequestID: attempt.RequestID,
					Attempts: retries, Err: err, At: time.Now().UTC(),
				})
				r.pendingMu.Lock()
				delete(r.attempts, attemptID)
				r.droppedAttempts++
				r.pendingMu.Unlock()
				r.removeAttemptOrder(attemptID)
				continue
			}
			delay := time.Duration(retries) * 100 * time.Millisecond
			if delay > maxPersistRetryDelay {
				delay = maxPersistRetryDelay
			}
			r.pendingMu.Lock()
			if current, exists := r.attempts[attemptID]; exists && current.attempt.ID == attempt.ID {
				current.retries = retries
				current.retryAt = now.Add(delay)
				r.attempts[attemptID] = current
			}
			r.pendingMu.Unlock()
			continue
		}
		r.pendingMu.Lock()
		delete(r.attempts, attemptID)
		r.pendingMu.Unlock()
		r.removeAttemptOrder(attemptID)
	}
}

func (r *RequestRecorder) removeAttemptOrder(attemptID string) {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	if len(r.attemptOrder) > 0 && r.attemptOrder[0] == attemptID {
		r.attemptOrder = r.attemptOrder[1:]
		return
	}
	for i, id := range r.attemptOrder {
		if id == attemptID {
			r.attemptOrder = append(r.attemptOrder[:i], r.attemptOrder[i+1:]...)
			return
		}
	}
}

func (r *RequestRecorder) recordFailure(failure PersistFailure) {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	r.recordFailureLocked(failure)
}

func (r *RequestRecorder) recordFailureLocked(failure PersistFailure) {
	const keep = 128
	r.failures = append(r.failures, failure)
	if len(r.failures) > keep {
		r.failures = append([]PersistFailure(nil), r.failures[len(r.failures)-keep:]...)
	}
}

// PersistFailures returns a snapshot of records that exhausted their retry
// budget. It is intentionally bounded and safe to call during shutdown.
func (r *RequestRecorder) PersistFailures() []PersistFailure {
	if r == nil {
		return nil
	}
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	return append([]PersistFailure(nil), r.failures...)
}

// DroppedAuxiliaryDetails returns the number of stream diagnostics / usage
// detail writes dropped because the bounded auxiliary queue was full. Start,
// Finish and Attempt records are never counted here because they are not
// droppable.
func (r *RequestRecorder) DroppedAuxiliaryDetails() uint64 {
	if r == nil {
		return 0
	}
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	return r.droppedAuxiliary
}

// DroppedAttempts returns attempts discarded after the bounded persistence
// retry budget was exhausted. Attempts also remain in PersistFailures as
// structured diagnostics; this counter makes the loss observable to metrics.
func (r *RequestRecorder) DroppedAttempts() uint64 {
	if r == nil {
		return 0
	}
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	return r.droppedAttempts
}

// FlushTimeouts returns the number of CloseContext calls that reached their
// deadline before the bounded shutdown drain completed.
func (r *RequestRecorder) FlushTimeouts() uint64 {
	if r == nil {
		return 0
	}
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	return r.flushTimeouts
}

// clearPending acknowledges only the fields captured before the store call.
// A newer update that arrived while the write was in flight keeps its own
// pending bit, so it is not silently lost.
func (r *RequestRecorder) clearPending(id string, state *pendingRequest, version uint64, start bool) {
	r.pendingMu.Lock()
	defer r.pendingMu.Unlock()
	if r.pending[id] != state && r.retryBacklog[id] != state {
		return
	}
	if start {
		if state.startVersion != version {
			return
		}
		state.startPending = false
	} else {
		if state.latestVersion != version {
			return
		}
		state.latestPending = false
	}
	if !state.startPending && !state.latestPending {
		if r.pending[id] == state {
			delete(r.pending, id)
		}
		if r.retryBacklog[id] == state {
			delete(r.retryBacklog, id)
			for i, key := range r.retryOrder {
				if key == id {
					r.retryOrder = append(r.retryOrder[:i], r.retryOrder[i+1:]...)
					break
				}
			}
		}
	}
}

func (r *RequestRecorder) extraCount() int {
	return len(r.extra)
}

func (r *RequestRecorder) enqueueExtra(label string, fn func(context.Context) error) {
	if r == nil {
		return
	}
	r.pendingMu.Lock()
	if r.closed {
		r.droppedAuxiliary++
		r.pendingMu.Unlock()
		return
	}
	select {
	case r.extra <- logTask{label: label, fn: fn}:
		r.pendingMu.Unlock()
	default:
		r.droppedAuxiliary++
		r.pendingMu.Unlock()
		logf("request recorder auxiliary queue full, dropping %s", label)
	}
}

func (r *RequestRecorder) runTask(task logTask) {
	if task.fn == nil {
		return
	}
	if err := task.fn(r.closeCtx); err != nil && !errors.Is(err, context.Canceled) {
		logf("%s: %v", task.label, err)
	}
}

func terminalRequestStatus(status string) bool {
	switch strings.TrimSpace(status) {
	case accounts.RequestStatusOK, accounts.RequestStatusError,
		accounts.RequestStatusIncomplete, accounts.RequestStatusCanceled:
		return true
	default:
		return false
	}
}

func (r *RequestRecorder) noteCompletion(log accounts.RequestLog) {
	if r == nil || !terminalRequestStatus(log.Status) {
		return
	}
	acc := strings.TrimSpace(log.AccountID)
	if acc == "" {
		return
	}
	r.recentMu.Lock()
	defer r.recentMu.Unlock()
	r.recent = append(r.recent, RecentCompletion{
		RequestID: strings.TrimSpace(log.ID),
		AccountID: acc,
		Status:    strings.TrimSpace(log.Status),
		At:        time.Now(),
	})
	const capN = 64
	if len(r.recent) > capN {
		r.recent = append([]RecentCompletion(nil), r.recent[len(r.recent)-capN:]...)
	}
}

// DrainRecentCompletions returns and clears finishes recorded since the last drain.
func (r *RequestRecorder) DrainRecentCompletions() []RecentCompletion {
	if r == nil {
		return nil
	}
	r.recentMu.Lock()
	defer r.recentMu.Unlock()
	out := r.recent
	r.recent = nil
	return out
}

const openRequestCap = 512

// selectingMinDwell keeps a request in the /api/live selecting (queue)
// projection for at least this long after Start, even after BindAccount.
// Display-only: BindAccount / Acquire / pickNext are not delayed.
// ~1.6s so Overview's expanded ~400ms /api/live poll can catch several frames
// (collapsed poll is 2.5s and would miss a 500ms window).
const selectingMinDwell = 1600 * time.Millisecond

func (r *RequestRecorder) noteOpen(log accounts.RequestLog) {
	if r == nil {
		return
	}
	id := strings.TrimSpace(log.ID)
	if id == "" {
		return
	}
	started := log.CreatedAt
	if started.IsZero() {
		started = time.Now().UTC()
	} else {
		started = started.UTC()
	}
	status := strings.TrimSpace(log.Status)
	if status == "" {
		status = accounts.RequestStatusStarted
	}
	r.openMu.Lock()
	defer r.openMu.Unlock()
	if r.open == nil {
		r.open = make(map[string]*OpenRequest)
	}
	r.open[id] = &OpenRequest{
		ID:             id,
		RequestedModel: strings.TrimSpace(log.RequestedModel),
		AccountID:      strings.TrimSpace(log.AccountID),
		Status:         status,
		StartedAt:      started,
	}
	r.trimOpenLocked()
}

// BindAccount records Pool.Acquire onto an open request (选号 → running slot).
// No-op when the request was never Start-registered.
func (r *RequestRecorder) BindAccount(requestID, accountID string) {
	if r == nil {
		return
	}
	requestID = strings.TrimSpace(requestID)
	accountID = strings.TrimSpace(accountID)
	if requestID == "" || accountID == "" {
		return
	}
	r.openMu.Lock()
	defer r.openMu.Unlock()
	if o, ok := r.open[requestID]; ok {
		o.AccountID = accountID
		if o.BoundAt.IsZero() {
			o.BoundAt = time.Now().UTC()
		}
	}
}

// UnbindAccount clears the pool bind on Release (failover returns to 选号;
// terminal Finish still deletes via clearOpen).
func (r *RequestRecorder) UnbindAccount(requestID, accountID string) {
	if r == nil {
		return
	}
	requestID = strings.TrimSpace(requestID)
	accountID = strings.TrimSpace(accountID)
	if requestID == "" {
		return
	}
	r.openMu.Lock()
	defer r.openMu.Unlock()
	o, ok := r.open[requestID]
	if !ok {
		return
	}
	if accountID == "" || o.AccountID == "" || o.AccountID == accountID {
		o.AccountID = ""
		o.BoundAt = time.Time{}
	}
}

func (r *RequestRecorder) clearOpen(requestID string) {
	if r == nil {
		return
	}
	requestID = strings.TrimSpace(requestID)
	if requestID == "" {
		return
	}
	r.openMu.Lock()
	defer r.openMu.Unlock()
	delete(r.open, requestID)
}

// SelectingRequests returns open requests still in 选号 for the InflightLiveCard
// waiting queue (FIFO by StartedAt). Real binds still set AccountID on the
// open map immediately; this projection also keeps recently-bound requests
// until selectingMinDwell after StartedAt so the UI can see the wait rail.
// Bound-within-dwell entries keep AccountID so the card can fly queue→slot.
// Does not block Pool.Acquire / pickNext.
func (r *RequestRecorder) SelectingRequests() []OpenRequest {
	if r == nil {
		return nil
	}
	r.openMu.Lock()
	defer r.openMu.Unlock()
	now := time.Now().UTC()
	out := make([]OpenRequest, 0, len(r.open))
	for _, o := range r.open {
		if o == nil {
			continue
		}
		cp := *o
		if strings.TrimSpace(cp.AccountID) != "" {
			if !now.Before(cp.StartedAt.Add(selectingMinDwell)) {
				continue
			}
			// Still selecting for display; keep AccountID for queue→slot handoff.
		}
		out = append(out, cp)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// BoundRequests returns open requests currently attached to a pool account
// (post-Acquire), FIFO by BoundAt then StartedAt. Used by /api/live occupancy
// so InflightLiveCard can show per-concurrency-cell model + elapsed — not one
// timer for the whole account. Includes dwell-bound entries (still on the
// selecting rail) so the target cell exists for queue→slot fly-in.
func (r *RequestRecorder) BoundRequests() []OpenRequest {
	if r == nil {
		return nil
	}
	r.openMu.Lock()
	defer r.openMu.Unlock()
	out := make([]OpenRequest, 0, len(r.open))
	for _, o := range r.open {
		if o == nil || strings.TrimSpace(o.AccountID) == "" {
			continue
		}
		out = append(out, *o)
	}
	sort.SliceStable(out, func(i, j int) bool {
		bi, bj := out[i].BoundAt, out[j].BoundAt
		if bi.IsZero() {
			bi = out[i].StartedAt
		}
		if bj.IsZero() {
			bj = out[j].StartedAt
		}
		if !bi.Equal(bj) {
			return bi.Before(bj)
		}
		if !out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].StartedAt.Before(out[j].StartedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (r *RequestRecorder) trimOpenLocked() {
	if len(r.open) <= openRequestCap {
		return
	}
	// Prefer dropping unbound selecting entries first, then oldest overall.
	type ranked struct {
		id      string
		started time.Time
		bound   bool
	}
	all := make([]ranked, 0, len(r.open))
	for id, o := range r.open {
		all = append(all, ranked{id: id, started: o.StartedAt, bound: strings.TrimSpace(o.AccountID) != ""})
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].bound != all[j].bound {
			return !all[i].bound && all[j].bound // unbound first
		}
		if !all[i].started.Equal(all[j].started) {
			return all[i].started.Before(all[j].started)
		}
		return all[i].id < all[j].id
	})
	for len(r.open) > openRequestCap && len(all) > 0 {
		delete(r.open, all[0].id)
		all = all[1:]
	}
}

func (r *RequestRecorder) Attempt(attempt accounts.RequestAttempt) {
	if r != nil && attempt.RequestID != "" && !attempt.StartedAt.IsZero() {
		r.openMu.Lock()
		if open := r.open[attempt.RequestID]; open != nil && open.UpstreamAt.IsZero() {
			open.UpstreamAt = attempt.StartedAt.UTC()
			if !open.StartedAt.IsZero() && !open.UpstreamAt.Before(open.StartedAt) {
				ms := int(open.UpstreamAt.Sub(open.StartedAt).Milliseconds())
				attempt.UpstreamStartMs = &ms
			}
		}
		r.openMu.Unlock()
	}
	if strings.TrimSpace(attempt.ID) == "" {
		return
	}
	r.pendingMu.Lock()
	now := time.Now().UTC()
	if r.closed {
		if _, exists := r.attempts[attempt.ID]; !exists {
			r.attemptOrder = append(r.attemptOrder, attempt.ID)
		}
		r.attempts[attempt.ID] = pendingAttempt{attempt: attempt, retryAt: now}
		r.pendingMu.Unlock()
		r.notify()
		return
	}
	if _, exists := r.attempts[attempt.ID]; !exists {
		r.attemptOrder = append(r.attemptOrder, attempt.ID)
	}
	r.attempts[attempt.ID] = pendingAttempt{attempt: attempt, retryAt: now}
	r.pendingMu.Unlock()
	r.notify()
}

func (r *RequestRecorder) StreamDiagnostic(diagnostic accounts.RequestStreamDiagnostic) {
	r.enqueueExtra("insert request stream diagnostic", func(ctx context.Context) error {
		return r.store.InsertRequestStreamDiagnostic(ctx, diagnostic)
	})
}

func (r *RequestRecorder) UsageDetail(detail accounts.RequestUsageDetail) {
	r.enqueueExtra("insert request usage detail", func(ctx context.Context) error {
		return r.store.InsertRequestUsageDetail(ctx, detail)
	})
}

func (r *RequestRecorder) PurgeLoop(stop <-chan struct{}, every time.Duration) {
	r.MaintenanceLoop(stop, every)
}

// MaintenanceLoop is the periodic safety net around retention and abandoned
// request rows. Startup reconcile alone cannot repair a lease lost by a worker
// crash while the gateway keeps running. Retention uses the caller-supplied
// cadence (normally hourly), while stale-open reconciliation runs at least
// once per minute as required by the request-ledger contract. The stale window
// is deliberately longer than any expected SSE; rows touched by a live handler
// keep moving to streaming/terminal before it elapses.
func (r *RequestRecorder) MaintenanceLoop(stop <-chan struct{}, every time.Duration) {
	if r == nil {
		return
	}
	if every <= 0 {
		every = time.Hour
	}
	purgeTicker := time.NewTicker(every)
	defer purgeTicker.Stop()
	staleEvery := every
	if staleEvery > staleRequestScanInterval {
		staleEvery = staleRequestScanInterval
	}
	staleTicker := time.NewTicker(staleEvery)
	defer staleTicker.Stop()
	r.purgeOnce()
	r.reconcileStaleOnce()
	for {
		select {
		case <-stop:
			return
		case <-purgeTicker.C:
			r.purgeOnce()
		case <-staleTicker.C:
			r.reconcileStaleOnce()
		}
	}
}

func (r *RequestRecorder) maintenanceOnce() {
	r.retryBacklogOnce()
	r.purgeOnce()
	reconcileStaleOnceForStore(r.store, accounts.RequestErrorCodeGatewayRestart)
}

func (r *RequestRecorder) reconcileStaleOnce() {
	reconcileStaleOnceForStore(r.store, "gateway_stale")
}

// reconcileStaleOnceForStore terminalizes abandoned rows through the same
// lifecycle rules as startup reconcile, with an explicit reason code. The
// at-most-once guard on terminal status keeps startup, periodic reconcile,
// and detail expiry from conflicting with a real Finish.
func reconcileStaleOnceForStore(store RequestPersister, reasonCode string) {
	now := time.Now().UTC()
	var (
		n   int64
		err error
		ok  bool
	)
	if typed, found := store.(interface {
		ReconcileStaleRequestLogsWithReason(context.Context, time.Time, time.Duration, string) (int64, error)
	}); found {
		n, err = typed.ReconcileStaleRequestLogsWithReason(context.Background(), now, StaleRequestThreshold, reasonCode)
		ok = true
	} else if legacy, found := store.(interface {
		ReconcileStaleRequestLogs(context.Context, time.Time, time.Duration) (int64, error)
	}); found {
		n, err = legacy.ReconcileStaleRequestLogs(context.Background(), now, StaleRequestThreshold)
		ok = true
	}
	if !ok {
		return
	}
	if err != nil {
		logf("reconcile stale request logs: %v", err)
	} else if n > 0 {
		logf("reconciled %d stale request log(s)", n)
	}
}

// purgeOnce runs retention on the caller's goroutine.
//
// It must not go through the request-log write queue: that queue drops work
// when it is full, so a busy gateway could silently stop pruning and grow the
// database forever. PurgeLoop owns a dedicated goroutine, and the store is
// bounded by a small connection pool, so running the statements here only
// queues behind other SQLite work rather than being thrown away.
func (r *RequestRecorder) purgeOnce() {
	ctx := context.Background()
	changed := false
	// Stage one: drop the detail, keep the totals. Doing this before the
	// delete means a crash between the two stages leaves totals behind
	// rather than losing them.
	if expired, err := r.store.ExpireRequestLogDetail(ctx, time.Duration(RetentionDays())*24*time.Hour); err != nil {
		logf("expire request log detail: %v", err)
	} else if expired > 0 {
		changed = true
		logf("expired detail of %d request logs (totals kept)", expired)
	}
	// Stage two: delete rows past the totals window, and enforce the row
	// caps. A row whose detail is already gone counts against the totals
	// cap, not the detail cap, so the caps do not fight each other.
	keep := time.Duration(TotalsRetentionDays()) * 24 * time.Hour
	if affected, err := r.store.PurgeRequestLogs(ctx, keep, MaxLogRows()); err != nil {
		logf("purge request logs: %v", err)
	} else if affected > 0 {
		changed = true
		logf("purged or expired %d request log rows", affected)
	}
	// Check-in history has its own 730-day default and must not be shortened
	// accidentally by a smaller request-log totals setting.
	if purger, ok := r.store.(interface {
		PurgeCheckinRecords(context.Context, time.Duration) (int64, error)
	}); ok {
		if purged, err := purger.PurgeCheckinRecords(ctx, 0); err != nil {
			logf("purge checkin records: %v", err)
		} else if purged > 0 {
			changed = true
			logf("purged %d check-in records", purged)
		}
	}
	// Response/conversation state has an explicit TTL and must be reclaimed in
	// production, not only lazily when a row happens to be read. State-event
	// history is bounded similarly while retaining the newest version fence.
	if purger, ok := r.store.(interface {
		PurgeExpiredResponseStates(context.Context, time.Time) (int64, error)
	}); ok {
		if purged, err := purger.PurgeExpiredResponseStates(ctx, time.Now().UTC()); err != nil {
			logf("purge expired response states: %v", err)
		} else if purged > 0 {
			changed = true
			logf("purged %d expired response states", purged)
		}
	}
	if pruner, ok := r.store.(interface {
		PruneStateEvents(context.Context, time.Time) (int64, error)
	}); ok {
		if pruned, err := pruner.PruneStateEvents(ctx, time.Now().UTC().Add(-time.Duration(StateEventRetentionDays())*24*time.Hour)); err != nil {
			logf("prune state events: %v", err)
		} else if pruned > 0 {
			changed = true
			logf("pruned %d state events", pruned)
		}
	}
	// The age window alone cannot bound this ledger: every row carries a full
	// account snapshot and observations arrive continuously, so a busy gateway
	// outgrows any fixed window. Cap the retained history per entity as well.
	if pruner, ok := r.store.(interface {
		PruneStateEventsToLimit(context.Context, int) (int64, error)
	}); ok {
		if pruned, err := pruner.PruneStateEventsToLimit(ctx, StateEventMaxPerEntity()); err != nil {
			logf("prune state events to limit: %v", err)
		} else if pruned > 0 {
			changed = true
			logf("pruned %d state events beyond the per-entity cap", pruned)
		}
	}
	if pruner, ok := r.store.(interface {
		PruneQuotaFacts(context.Context, time.Time) (int64, error)
	}); ok {
		// Keep 30 days of quota history for diagnostics while PruneQuotaFacts
		// always preserves the newest fact (and its confidence floor) per account.
		if pruned, err := pruner.PruneQuotaFacts(ctx, time.Now().UTC().Add(-30*24*time.Hour)); err != nil {
			logf("prune quota facts: %v", err)
		} else if pruned > 0 {
			changed = true
			logf("pruned %d old quota facts", pruned)
		}
	}
	if !changed {
		return
	}
	reclaimer, ok := r.store.(interface {
		ReclaimSQLiteFreelist(context.Context) (bool, int, error)
	})
	if !ok {
		return
	}
	if reclaimed, freelist, err := reclaimer.ReclaimSQLiteFreelist(ctx); err != nil {
		logf("reclaim sqlite freelist: %v", err)
	} else if reclaimed {
		logf("reclaimed sqlite freelist pages=%d", freelist)
	}
}

func (r *RequestRecorder) Store() RequestStore {
	if r == nil || r.store == nil {
		return nil
	}
	store, _ := r.store.(RequestStore)
	return store
}

func NormalizeStatsHours(hours int) int {
	if hours != 1 && hours != 24 && hours != 168 {
		return 24
	}
	return hours
}

func (r *RequestRecorder) Stats(ctx context.Context, query StatsQuery) (accounts.RequestStats, error) {
	store := r.Store()
	if store == nil {
		return accounts.RequestStats{}, fmt.Errorf("request logs unavailable")
	}
	return r.statsCache.get(ctx, store, query.options(), RequestQuery.SummarizeRequestLogsWith)
}

func (r *RequestRecorder) Usage(ctx context.Context, query StatsQuery) (accounts.RequestUsage, error) {
	store := r.Store()
	if store == nil {
		return accounts.RequestUsage{}, fmt.Errorf("request logs unavailable")
	}
	// Usage has fixed dimensions and rankings regardless of the stats view.
	query.Dims, query.Limit = nil, 0
	return r.usageCache.get(ctx, store, query.options(), func(s RequestQuery, ctx context.Context, opts accounts.RequestStatsOptions) (accounts.RequestUsage, error) {
		return s.SummarizeRequestUsage(ctx, opts.From, opts.To, opts.APIKeyID)
	})
}

func (r *RequestRecorder) StatsCacheSize() int {
	if r == nil {
		return 0
	}
	r.statsCache.mu.Lock()
	defer r.statsCache.mu.Unlock()
	return len(r.statsCache.cached)
}

// ClearRequestLogs prevents old reads from repopulating either cache after
// the operator clears the underlying rows.
func (r *RequestRecorder) ClearRequestLogs(ctx context.Context) (int64, error) {
	store := r.Store()
	if store == nil {
		return 0, fmt.Errorf("request logs unavailable")
	}
	n, err := store.ClearRequestLogs(ctx)
	if err == nil {
		r.statsCache.reset(false)
		r.usageCache.reset(false)
	}
	return n, err
}

// CostBreakdown prices usage in the window against official list prices where
// available, and always reports consumed quota. Live (uncached): the panel is
// opened on demand and the hourly aggregate is cheap. apiKeyID narrows the
// window to one console key ("" = every key).
func (r *RequestRecorder) CostBreakdown(ctx context.Context, from, to time.Time, apiKeyID string) (accounts.CostBreakdown, error) {
	store := r.Store()
	if store == nil {
		return accounts.CostBreakdown{}, fmt.Errorf("request logs unavailable")
	}
	rows, err := store.SummarizeModelCosts(ctx, from, to, strings.TrimSpace(apiKeyID))
	if err != nil {
		return accounts.CostBreakdown{}, err
	}
	span := to.Sub(from)
	return accounts.BuildCostBreakdown(rows, from, to, span > 48*time.Hour), nil
}

func logf(format string, args ...any) {
	log.Printf("[logs] "+format, args...)
}
