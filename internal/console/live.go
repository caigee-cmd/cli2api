package console

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

// LiveAccount is the per-account slice of the live concurrency snapshot
// (LiveStrip / sidebar). Kept for backward compatibility.
type LiveAccount struct {
	ID          string `json:"id"`
	InFlight    int    `json:"in_flight"`
	MaxInFlight int    `json:"max_inflight"`
	Enabled     bool   `json:"enabled"`
}

// LiveWorker is one account-pool slot projected for the Overview「实时进行中」
// card. Stage-1 UI still mocks jobs/depth; Stage-3 swaps workers/rate_limits/
// sticky onto this shape without a parallel /api/inflight*.
type LiveWorker struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Provider    string `json:"provider"`
	Busy        bool   `json:"busy"`
	InFlight    int    `json:"in_flight"`
	MaxInFlight int    `json:"max_inflight"`
	Enabled     bool   `json:"enabled"`
	RateLimited bool   `json:"rate_limited"`
	// ModelLimited is true when at least one model-scoped cooldown is active.
	// It must not pause the account slot: the pool still routes the account's
	// other models. RateLimited stays account-wide only.
	ModelLimited bool `json:"model_limited,omitempty"`
	// Progress is a legacy occupancy ratio (in_flight/max_inflight). The
	// Overview card no longer treats it as % toward completion — busy slots
	// use an indeterminate shimmer; keep the field for API compat.
	Progress float64 `json:"progress"`
	// StartedAt is RFC3339 wall-clock when the pool slot went busy
	// (InFlight 0→1). Empty when idle. UI shows real elapsed from this.
	StartedAt string `json:"started_at,omitempty"`
	// LastErrorKind is AccountView.LastErrorKind — fallback when a busy→idle
	// transition has no matching recent_completions entry yet.
	LastErrorKind string `json:"last_error_kind,omitempty"`
}

// LiveRateLimit is one active account-wide or model-scoped cooldown window,
// read from AccountView.DownUntil / ModelCooldowns (already projected from
// Pool DownUntil / ModelDownUntil). Console never invents a second cooldown
// state machine here.
type LiveRateLimit struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	AccountID   string `json:"account_id"`
	Model       string `json:"model,omitempty"`
	Until       string `json:"until"`
	RemainingMs int64  `json:"remaining_ms"`
}

// LiveSnapshot is the cheap payload behind /api/live, polled every few
// seconds by the overview live strip and (Stage-3) the inflight card.
// LiveCompletion is one terminal request finish drained from the request
// recorder for this /api/live poll (busy→idle Done vs Failed routing).
type LiveCompletion struct {
	// RequestID identifies the finished open request so InflightLiveCard can
	// fly that concurrency cell to Done/Failed independently (not whole account).
	RequestID string `json:"request_id,omitempty"`
	AccountID string `json:"account_id"`
	Status    string `json:"status"`
}

// LiveJob is one selecting (选号) or bound occupancy request for the
// InflightLiveCard. Status reuses accounts.RequestStatus* — not a new state
// machine. Queue uses unbound/dwell selecting; Occupancy uses BoundRequests
// (per-cell model + started_at). Workers still carry Pool InFlight counts.
type LiveJob struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	StartedAt string `json:"started_at,omitempty"`
	// AccountID: dwell fly target on Queue; always set on Occupancy.
	AccountID string `json:"account_id,omitempty"`
}

type LiveSnapshot struct {
	Time              string                        `json:"time"`
	InFlight          int                           `json:"in_flight"`
	Capacity          int                           `json:"capacity"`
	RPM               int                           `json:"rpm"`
	Accounts          []LiveAccount                 `json:"accounts"`
	Workers           []LiveWorker                  `json:"workers"`
	RateLimits        []LiveRateLimit               `json:"rate_limits"`
	Sticky            executor.SessionAffinityStats `json:"sticky"`
	RecentCompletions []LiveCompletion              `json:"recent_completions,omitempty"`
	// Queue is Prepare→Acquire 选号 (RequestStatusStarted / dwell).
	Queue []LiveJob `json:"queue,omitempty"`
	// Occupancy is bound open requests (one per concurrency cell) with model
	// name and per-request started_at (Bind time) for InflightLiveCard.
	Occupancy []LiveJob `json:"occupancy,omitempty"`
}

// buildLiveSnapshotFromMeta joins thin store rows with one pool LiveSlots
// snapshot and projects the Overview live card. It keeps time.Time values
// from the pool (no RFC3339 format→parse round-trip) and never builds the
// heavier AccountView used by the accounts list.
func buildLiveSnapshotFromMeta(metas []accounts.LiveAccountMeta, slots map[string]executor.LiveSlot, rpm int, sticky executor.SessionAffinityStats, now time.Time) LiveSnapshot {
	out := LiveSnapshot{
		Time:       now.Format(time.RFC3339),
		RPM:        rpm,
		Accounts:   make([]LiveAccount, 0, len(metas)),
		Workers:    make([]LiveWorker, 0, len(metas)),
		RateLimits: make([]LiveRateLimit, 0),
		Queue:      make([]LiveJob, 0),
		Occupancy:  make([]LiveJob, 0),
		Sticky:     sticky,
	}
	for _, meta := range metas {
		maxInFlight := accounts.DefaultMaxInFlightValue(meta.MaxInFlight)
		slot := slots[meta.ID]
		out.InFlight += slot.InFlight
		if meta.Enabled {
			out.Capacity += maxInFlight
		}
		out.Accounts = append(out.Accounts, LiveAccount{
			ID: meta.ID, InFlight: slot.InFlight, MaxInFlight: maxInFlight, Enabled: meta.Enabled,
		})

		name := strings.TrimSpace(meta.Name)
		if name == "" {
			name = meta.ID
		}
		accountLimited := cooldownActiveTime(slot.DownUntil, now)
		modelLimited := false
		for model, until := range slot.ModelDownUntil {
			if !cooldownActiveTime(until, now) {
				continue
			}
			modelLimited = true
			untilStr := until.UTC().Format(time.RFC3339)
			label := name
			if model != "" {
				label = fmt.Sprintf("%s · %s", name, model)
			}
			out.RateLimits = append(out.RateLimits, LiveRateLimit{
				ID:          fmt.Sprintf("%s:%s", meta.ID, model),
				Label:       label,
				AccountID:   meta.ID,
				Model:       model,
				Until:       untilStr,
				RemainingMs: remainingMsTime(until, now),
			})
		}
		if accountLimited {
			untilStr := slot.DownUntil.UTC().Format(time.RFC3339)
			out.RateLimits = append(out.RateLimits, LiveRateLimit{
				ID:          meta.ID,
				Label:       name,
				AccountID:   meta.ID,
				Until:       untilStr,
				RemainingMs: remainingMsTime(slot.DownUntil, now),
			})
		}

		progress := 0.0
		if maxInFlight > 0 && slot.InFlight > 0 {
			progress = float64(slot.InFlight) / float64(maxInFlight)
			if progress > 1 {
				progress = 1
			}
		}
		startedAt := ""
		if !slot.InFlightSince.IsZero() {
			startedAt = slot.InFlightSince.UTC().Format(time.RFC3339)
		}
		out.Workers = append(out.Workers, LiveWorker{
			ID: meta.ID, Name: name, Provider: meta.Provider,
			Busy: slot.InFlight > 0, InFlight: slot.InFlight, MaxInFlight: maxInFlight,
			Enabled: meta.Enabled, RateLimited: accountLimited,
			ModelLimited: modelLimited,
			Progress:     progress, StartedAt: startedAt,
			LastErrorKind: strings.TrimSpace(slot.LastKind),
		})
	}
	sort.SliceStable(out.RateLimits, func(i, j int) bool {
		if out.RateLimits[i].RemainingMs != out.RateLimits[j].RemainingMs {
			return out.RateLimits[i].RemainingMs > out.RateLimits[j].RemainingMs
		}
		return out.RateLimits[i].ID < out.RateLimits[j].ID
	})
	return out
}

// buildLiveSnapshot projects from AccountView rows (tests / legacy callers).
// Prefer buildLiveSnapshotFromMeta on the /api/live poll path.
func buildLiveSnapshot(views []accounts.AccountView, rpm int, sticky executor.SessionAffinityStats, now time.Time) LiveSnapshot {
	metas := make([]accounts.LiveAccountMeta, 0, len(views))
	slots := make(map[string]executor.LiveSlot, len(views))
	for _, v := range views {
		metas = append(metas, accounts.LiveAccountMeta{
			ID: v.ID, Name: v.Name, Provider: v.Provider,
			Enabled: v.Enabled, MaxInFlight: v.MaxInFlight,
		})
		slot := executor.LiveSlot{InFlight: v.InFlight, LastKind: strings.TrimSpace(v.LastErrorKind)}
		if since := strings.TrimSpace(v.InFlightSince); since != "" {
			if t, err := time.Parse(time.RFC3339, since); err == nil {
				slot.InFlightSince = t
			}
		}
		if until := strings.TrimSpace(v.DownUntil); until != "" {
			if t, err := time.Parse(time.RFC3339, until); err == nil {
				slot.DownUntil = t
			}
		}
		if len(v.ModelCooldowns) > 0 {
			slot.ModelDownUntil = make(map[string]time.Time, len(v.ModelCooldowns))
			for model, until := range v.ModelCooldowns {
				if t, err := time.Parse(time.RFC3339, strings.TrimSpace(until)); err == nil {
					slot.ModelDownUntil[model] = t
				}
			}
		}
		slots[v.ID] = slot
	}
	return buildLiveSnapshotFromMeta(metas, slots, rpm, sticky, now)
}

func cooldownActiveTime(until, now time.Time) bool {
	return !until.IsZero() && now.Before(until)
}

func remainingMsTime(until, now time.Time) int64 {
	if !cooldownActiveTime(until, now) {
		return 0
	}
	return until.Sub(now).Milliseconds()
}

func (h *Handler) stickyStats() executor.SessionAffinityStats {
	if h == nil || h.Executor == nil || h.Executor.SessionAffinity == nil {
		return executor.SessionAffinityStats{}
	}
	return h.Executor.SessionAffinity.Stats()
}

func (h *Handler) HandleLive(w http.ResponseWriter, r *http.Request) {
	metas, err := h.Control.Accounts.ListLiveMeta(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "account_list_failed", err.Error())
		return
	}
	var slots map[string]executor.LiveSlot
	if h.Pool != nil {
		slots = h.Pool.LiveSlots()
	}
	rpm := 0
	if h.Recorder != nil {
		rpm = h.Recorder.RecentRequests()
	}
	snap := buildLiveSnapshotFromMeta(metas, slots, rpm, h.stickyStats(), time.Now())
	if h.Recorder != nil {
		for _, c := range h.Recorder.DrainRecentCompletions() {
			snap.RecentCompletions = append(snap.RecentCompletions, LiveCompletion{
				RequestID: c.RequestID,
				AccountID: c.AccountID,
				Status:    c.Status,
			})
		}
		for _, q := range h.Recorder.SelectingRequests() {
			name := strings.TrimSpace(q.RequestedModel)
			if name == "" {
				name = q.ID
			}
			status := strings.TrimSpace(q.Status)
			if status == "" {
				status = accounts.RequestStatusStarted
			}
			snap.Queue = append(snap.Queue, LiveJob{
				ID:        q.ID,
				Name:      name,
				Status:    status,
				StartedAt: q.StartedAt.UTC().Format(time.RFC3339),
				AccountID: strings.TrimSpace(q.AccountID),
			})
		}
		for _, b := range h.Recorder.BoundRequests() {
			name := strings.TrimSpace(b.RequestedModel)
			if name == "" {
				name = b.ID
			}
			status := strings.TrimSpace(b.Status)
			if status == "" {
				status = accounts.RequestStatusStarted
			}
			started := b.BoundAt
			if started.IsZero() {
				started = b.StartedAt
			}
			snap.Occupancy = append(snap.Occupancy, LiveJob{
				ID:        b.ID,
				Name:      name,
				Status:    status,
				StartedAt: started.UTC().Format(time.RFC3339),
				AccountID: strings.TrimSpace(b.AccountID),
			})
		}
	}
	writeJSON(w, http.StatusOK, snap)
}
