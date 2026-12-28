package executor

import (
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// CoolScope is where a failure parks capacity.
//
//   - CoolScopeAccount: the whole account is unusable (auth / quota / not_ready).
//   - CoolScopeModel: only the named model is unusable; siblings keep serving.
//   - CoolScopeNone: catalog / invalid-request paths — no cooldown clock.
type CoolScope string

const (
	CoolScopeNone    CoolScope = "none"
	CoolScopeAccount CoolScope = "account"
	CoolScopeModel   CoolScope = "model"
)

// ReliabilityAction is the mature Retry / Fallback / Cool split.
//
//   - ActionRetry: try another healthy peer in the same route (account/seat).
//   - ActionFallback: escalate (aggregation tier / cross-group); still a peer pick
//     in this codebase, but callers may treat it as a stronger hop.
//   - ActionTerminal: stop the request; do not pick again.
type ReliabilityAction string

const (
	ActionRetry    ReliabilityAction = "retry"
	ActionFallback ReliabilityAction = "fallback"
	ActionTerminal ReliabilityAction = "terminal"
)

// Decision is the single reliability verdict after Classify.
// MarkClassified / routeLoop / sticky escapes must consume this instead of
// re-deriving scope and failover ad hoc.
type Decision struct {
	Scope    CoolScope
	Action   ReliabilityAction
	Cool     bool
	Duration time.Duration
	Wait     time.Duration
	Kind     string
	Model    string
	Source   string
	Message  string
	Status   int
	Code     string
	Type     string
}

// RetryPolicy is the per-kind retry budget for one request (LiteLLM-style).
// Zero means "no further peer hops for this kind" once consumed.
type RetryPolicy struct {
	RateLimit   int `json:"rate_limit"`
	Timeout     int `json:"timeout"`
	Unavailable int `json:"unavailable"`
	Auth        int `json:"auth"`
	Quota       int `json:"quota"`
	Default     int `json:"default"`
}

// DefaultRetryPolicy lets one request walk every eligible account before it
// gives up. The route wall-clock remains the hard safety bound, so a slow
// upstream cannot hold a request forever while a healthy later account is
// still available.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		RateLimit:   maxExhaustiveAttempts,
		Timeout:     maxExhaustiveAttempts,
		Unavailable: maxExhaustiveAttempts,
		Auth:        maxExhaustiveAttempts,
		Quota:       maxExhaustiveAttempts,
		Default:     maxExhaustiveAttempts,
	}
}

func (p RetryPolicy) budgetFor(kind string) int {
	switch kind {
	case accounts.KindRateLimit:
		return p.RateLimit
	case accounts.KindAuth:
		return p.Auth
	case accounts.KindQuota:
		return p.Quota
	case accounts.KindNotReady:
		return p.Auth
	case KindUnavailable:
		return p.Unavailable
	// Codes from ClassifyError for hung first-byte / idle / non-stream totals.
	case "stream_idle_timeout", "first_byte_timeout", "nonstream_timeout":
		return p.Timeout
	default:
		if strings.Contains(kind, "timeout") {
			return p.Timeout
		}
		return p.Default
	}
}

// budgetKey selects the KindBudget lane for a classified failure.
// Timeout Codes must win over Kind=unavailable so Timeout=4 applies instead
// of Unavailable=8 on hung first-byte / idle peer hops.
func budgetKey(c Classified) string {
	switch strings.TrimSpace(c.Code) {
	case "first_byte_timeout", "stream_idle_timeout", "nonstream_timeout":
		return c.Code
	}
	if kind := strings.TrimSpace(c.Kind); kind != "" {
		return kind
	}
	return "default"
}

// KindBudget tracks remaining peer hops per failure kind for one request.
type KindBudget struct {
	policy RetryPolicy
	left   map[string]int
}

func NewKindBudget(policy RetryPolicy) *KindBudget {
	return &KindBudget{policy: policy, left: map[string]int{}}
}

func (b *KindBudget) remaining(kind string) int {
	if b == nil {
		return 1
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = "default"
	}
	if v, ok := b.left[kind]; ok {
		return v
	}
	return b.policy.budgetFor(kind)
}

// Consume decrements the kind budget. Returns false when no hops remain.
func (b *KindBudget) Consume(kind string) bool {
	if b == nil {
		return true
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = "default"
	}
	left := b.remaining(kind)
	if left <= 0 {
		return false
	}
	b.left[kind] = left - 1
	return true
}

// Decide turns a Classified failure into an orthogonal reliability decision.
// hasPeer means another account/seat may still serve this route after exclude.
// kindLeft is remaining hops for this failure kind (before consuming).
func Decide(c Classified, hasPeer bool, kindLeft int) Decision {
	d := Decision{
		Kind:     c.Kind,
		Model:    strings.TrimSpace(c.Model),
		Source:   normalizeCooldownSource(c.Source),
		Message:  c.Message,
		Status:   c.Status,
		Code:     c.Code,
		Type:     c.Type,
		Duration: c.Cooldown,
		Wait:     c.RetryAfter,
	}
	if c.Kind == KindModelNotAvailable || c.Kind == KindInvalidRequest || c.Kind == KindCanceled {
		d.Scope = CoolScopeNone
		d.Cool = false
		if c.Failover && c.Kind != KindCanceled && hasPeer && kindLeft > 0 {
			d.Action = ActionRetry
		} else {
			d.Action = ActionTerminal
		}
		return d
	}
	d.Scope = coolScopeFor(c)
	d.Cool = c.Cooldown > 0 && d.Scope != CoolScopeNone
	switch {
	case !c.Failover:
		d.Action = ActionTerminal
	case !hasPeer || kindLeft <= 0:
		d.Action = ActionTerminal
	default:
		d.Action = ActionRetry
	}
	return d
}

func coolScopeFor(c Classified) CoolScope {
	if !modelScopedCooldown(c.Kind) {
		return CoolScopeAccount
	}
	if strings.TrimSpace(c.Model) == "" {
		// Model-scoped kinds without a model name must not invent an
		// account-wide park. Callers should fill Model before Decide; until
		// they do, treat as no cooldown clock (same as MarkClassified skip).
		return CoolScopeNone
	}
	return CoolScopeModel
}
