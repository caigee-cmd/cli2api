package executor

import (
	"sort"
	"strings"
	"time"
)

// CircuitPolicy is the soft-open fuse before a cooldown clock is written.
// Zero allowed fails means the first counted failure opens the circuit
// (historical cli2api behavior for auth/quota).
type CircuitPolicy struct {
	Auth        int
	Quota       int
	NotReady    int
	RateLimit   int
	Unavailable int
	Default     int
	// Window is how long failure counters live without an open cool.
	Window time.Duration
}

// DefaultCircuitPolicy preserves historical one-shot cool for every kind.
// Unit tests and explicit SetCircuitPolicy callers use this; the live process
// installs PersonalCircuitPolicy in app.New.
func DefaultCircuitPolicy() CircuitPolicy {
	return CircuitPolicy{
		Auth:        0,
		Quota:       0,
		NotReady:    0,
		RateLimit:   0,
		Unavailable: 0,
		Default:     0,
		Window:      time.Minute,
	}
}

// PersonalCircuitPolicy soft-opens capacity noise so a single 429 / brief 5xx
// does not park a personal-account model. Auth and quota still open on the
// first failure (another seat rarely helps the same broken identity).
func PersonalCircuitPolicy() CircuitPolicy {
	return CircuitPolicy{
		Auth:        0,
		Quota:       0,
		NotReady:    0,
		RateLimit:   1,
		Unavailable: 1,
		Default:     0,
		Window:      time.Minute,
	}
}

func (p CircuitPolicy) allowedFails(kind string) int {
	switch kind {
	case KindAuth:
		return p.Auth
	case KindQuota:
		return p.Quota
	case KindNotReady:
		return p.NotReady
	case KindRateLimit:
		return p.RateLimit
	case KindUnavailable:
		return p.Unavailable
	default:
		return p.Default
	}
}

type circuitCounter struct {
	count   int
	resetAt time.Time
}

// circuitKey scopes soft-open counters. Account-wide failures use the bare
// account id; model-scoped failures append the model so glm and deepseek do
// not share a fuse.
func circuitKey(accountID, model string, scope CoolScope) string {
	accountID = strings.TrimSpace(accountID)
	if scope == CoolScopeModel {
		model = cooldownModelKey(model)
		if model != "" {
			return accountID + "|" + model
		}
	}
	return accountID
}

// circuitShouldOpen increments the soft fuse and reports whether a cooldown
// clock must be written. hard bypasses the soft-open allowance so an explicit
// upstream reset is honored on the first failure. Callers hold Pool.mu.
func (p *Pool) circuitShouldOpen(accountID, model string, scope CoolScope, kind string, hard bool) bool {
	if p == nil {
		return true
	}
	policy := p.circuitPolicy
	if policy.Window <= 0 {
		policy = DefaultCircuitPolicy()
	}
	allowed := policy.allowedFails(kind)
	if hard {
		allowed = 0
	}
	key := circuitKey(accountID, model, scope)
	now := time.Now()
	if p.circuitCounts == nil {
		p.circuitCounts = map[string]circuitCounter{}
	}
	entry := p.circuitCounts[key]
	if entry.resetAt.IsZero() || now.After(entry.resetAt) {
		entry = circuitCounter{count: 0, resetAt: now.Add(policy.Window)}
	}
	entry.count++
	p.circuitCounts[key] = entry
	// allowed=0 → first failure opens (count 1 > 0).
	// allowed=1 → second failure opens (count 2 > 1).
	return entry.count > allowed
}

func (p *Pool) clearCircuitCounter(accountID, model string, scope CoolScope) {
	if p == nil || p.circuitCounts == nil {
		return
	}
	delete(p.circuitCounts, circuitKey(accountID, model, scope))
}

func (p *Pool) clearCircuitCountersForAccount(accountID string) {
	if p == nil || p.circuitCounts == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	prefix := accountID + "|"
	delete(p.circuitCounts, accountID)
	for key := range p.circuitCounts {
		if strings.HasPrefix(key, prefix) {
			delete(p.circuitCounts, key)
		}
	}
}

// SetCircuitPolicy replaces the soft-open fuse policy. Nil-safe.
func (p *Pool) SetCircuitPolicy(policy CircuitPolicy) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if policy.Window <= 0 {
		policy.Window = DefaultCircuitPolicy().Window
	}
	p.circuitPolicy = policy
}

// CircuitPolicySnapshot returns the live soft-open policy.
func (p *Pool) CircuitPolicySnapshot() CircuitPolicy {
	if p == nil {
		return DefaultCircuitPolicy()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.circuitPolicy
}

// CircuitCountViews returns a console-safe copy of soft-open counters.
func (p *Pool) CircuitCountViews() []CircuitCountView {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.circuitCounts) == 0 {
		return nil
	}
	out := make([]CircuitCountView, 0, len(p.circuitCounts))
	for key, entry := range p.circuitCounts {
		view := CircuitCountView{Key: key, Count: entry.count}
		if !entry.resetAt.IsZero() {
			view.ResetAt = entry.resetAt.UTC().Format(time.RFC3339)
		}
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
