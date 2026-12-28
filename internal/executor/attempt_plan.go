package executor

import (
	"strings"
	"time"
)

// AttemptStage identifies where in the attempt lifecycle an outcome occurred.
type AttemptStage string

const (
	AttemptStagePrepare  AttemptStage = "prepare"
	AttemptStageDispatch AttemptStage = "dispatch"
	AttemptStageHeaders  AttemptStage = "headers"
	AttemptStageStream   AttemptStage = "stream"
	AttemptStageTerminal AttemptStage = "terminal"
)

// AttemptCandidate is one concrete account/provider/member candidate selected
// for an attempt. Aggregated logical models carry the concrete upstream model
// and member identity here so failure accounting never blames the logical ID.
type AttemptCandidate struct {
	AccountID string
	Provider  string
	Region    string
	Model     string
	Member    string
}

// AttemptState is the per-attempt mutable input to DecideAttempt. It is built
// as a value and layered onto a copy of AttemptPlan, so the frozen request plan
// never changes while an attempt is in flight.
type AttemptState struct {
	HasPeer                bool
	KindBudgetLeft         int
	StreamHeadersCommitted bool
	CooldownScope          CoolScope
}

// AttemptPlan freezes the policy inputs for one logical request before the
// failover walk begins. It is immutable after construction.
type AttemptPlan struct {
	RequestID      string
	Deadline       time.Time
	Candidates     []AttemptCandidate
	Protocol       string
	Capability     string
	AllowFallbacks bool
	MemberBudget   int
	AccountBudget  int
	RetryBudget    RetryPolicy
	SessionKey     string
	PinFirstSeat   bool
	CooldownScope  CoolScope
	// StreamHeadersCommitted is true once the gateway has flushed upstream
	// response headers to the client; no later attempt may replace the upstream.
	StreamHeadersCommitted bool
	// HasPeer and KindBudgetLeft are the routing-loop inputs used by Decide.
	HasPeer        bool
	KindBudgetLeft int
}

// CandidateCount reports how many concrete candidates were frozen into the
// plan. It is used only to distinguish a real plan from the minimal zero-value
// plans direct routeLoop tests construct.
func (p AttemptPlan) CandidateCount() int { return len(p.Candidates) }

// WithAttemptState layers per-attempt state onto a copy of the immutable plan.
// The receiver and its candidate slice are never modified.
func (p AttemptPlan) WithAttemptState(state AttemptState) AttemptPlan {
	p.HasPeer = state.HasPeer
	p.KindBudgetLeft = state.KindBudgetLeft
	p.StreamHeadersCommitted = state.StreamHeadersCommitted
	if state.CooldownScope != "" {
		p.CooldownScope = state.CooldownScope
	}
	return p
}

// CandidateFor returns the frozen candidate for accountID, if any. The
// returned value is a copy; callers cannot mutate the plan snapshot.
func (p AttemptPlan) CandidateFor(accountID string) (AttemptCandidate, bool) {
	for _, candidate := range p.Candidates {
		if candidate.AccountID == accountID {
			return candidate, true
		}
	}
	return AttemptCandidate{}, false
}

// AttemptOutcome records the observed result of one attempt. Usage provenance
// is carried even on failures so the ledger can distinguish confirmed upstream
// numbers from estimated or unknown values.
type AttemptOutcome struct {
	Stage                   AttemptStage
	AccountID               string
	Provider                string
	Model                   string
	Member                  string
	ErrorKind               string
	ErrorCode               string
	ErrorSource             string
	ErrorMessage            string
	Status                  int
	Type                    string
	ClientResponseCommitted bool
	FailoverAllowed         bool
	CooldownScope           CoolScope
	Cooldown                time.Duration
	RetryAfter              time.Duration
	UsageValue              int64
	UsageUnit               string
	UsageSource             string
	UsageEstimated          bool
	UsageReconciled         bool
	Credits                 *float64
}

// ReliabilityDecision is the single normalized verdict for one attempt. It
// combines retry/fallback/terminal action, cooldown scope and exact failure
// identity so callers never re-derive policy ad hoc.
type ReliabilityDecision struct {
	Action        ReliabilityAction
	Scope         CoolScope
	Cool          bool
	Duration      time.Duration
	Wait          time.Duration
	Failover      bool
	Reason        string
	AccountID     string
	Provider      string
	Model         string
	Member        string
	CooldownUntil time.Time
}

// Decide evaluates an attempt outcome against its immutable plan. The existing
// Decide function remains the per-classification primitive; DecideAttempt adds
// the plan/outcome invariants: committed client responses, disabled fallbacks
// and terminal stages always stop the walk.
func DecideAttempt(plan AttemptPlan, outcome AttemptOutcome) ReliabilityDecision {
	classified := Classified{
		Kind:       outcome.ErrorKind,
		Status:     outcome.Status,
		Failover:   outcome.FailoverAllowed,
		Cooldown:   outcome.Cooldown,
		Code:       outcome.ErrorCode,
		Type:       outcome.Type,
		Message:    outcome.ErrorMessage,
		RetryAfter: outcome.RetryAfter,
		Model:      outcome.Model,
		Source:     outcome.ErrorSource,
	}
	decision := Decide(classified, plan.HasPeer, plan.KindBudgetLeft)
	out := ReliabilityDecision{
		Action:    decision.Action,
		Scope:     decision.Scope,
		Cool:      decision.Cool,
		Duration:  decision.Duration,
		Wait:      decision.Wait,
		AccountID: outcome.AccountID,
		Provider:  outcome.Provider,
		Model:     outcome.Model,
		Member:    outcome.Member,
	}
	terminal := func(reason string) ReliabilityDecision {
		out.Action = ActionTerminal
		out.Failover = false
		out.Reason = reason
		return out
	}
	switch {
	case outcome.ClientResponseCommitted || plan.StreamHeadersCommitted:
		return terminal("response_committed")
	case outcome.Stage == AttemptStageTerminal:
		return terminal("terminal_stage")
	case !plan.AllowFallbacks:
		return terminal("fallbacks_disabled")
	case outcome.ErrorKind == KindInvalidRequest || outcome.ErrorKind == KindCanceled:
		return terminal("non_failover_error")
	case strings.Contains(strings.ToLower(outcome.ErrorCode), "tls") || strings.Contains(strings.ToLower(outcome.ErrorCode), "certificate"):
		return terminal("tls_verify_error")
	}
	if out.Action == ActionTerminal {
		out.Failover = false
		out.Reason = "terminal"
		return out
	}
	out.Failover = true
	out.Reason = "retry"
	if out.Cool && out.Duration > 0 {
		out.CooldownUntil = time.Now().Add(out.Duration)
	}
	return out
}
