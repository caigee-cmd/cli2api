package route

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// Candidate is a routable account snapshot (mirrors executor pool item fields
// needed for selection without importing executor).
type Candidate struct {
	ID             string
	Provider       string
	Region         string
	Ready          bool
	InFlight       int
	MaxInFlight    int
	DownUntilOK    bool // true when not cooled down
	ScheduleClosed bool // true when availability window rejects the request
	HasModel       bool
	Priority       int // higher wins (maps from account weight / member priority)
	// ProviderFamily groups FEFO expiry races (executor fills via
	// accounts.NormalizeProviderFamily). Empty falls back to Provider.
	ProviderFamily string
	// FEFOExpiry is the nearest live credit-package EndsAt unix second.
	// Zero means unknown / untracked (not eligible for earliest-day narrow).
	FEFOExpiry int64
	// FEFORemaining and FEFOResetAt are the quota-window tie-break inputs.
	// They only narrow candidates when every peer has a known, equal remaining
	// value and every peer reports a future reset time.
	FEFORemaining      float64
	FEFORemainingKnown bool
	FEFOResetAt        int64
	// QuotaBoost is an additive weight used by adaptive selection for accounts
	// whose live credits expire soon. Zero preserves the historical score.
	QuotaBoost float64
	// AggPriority is canvas / member priority for aggregation tiers (lower
	// wins). Zero with StrategyAggPriority still participates; callers set
	// explicit values from PriorityResolver.
	AggPriority int
	// Adaptive is optional live health for StrategyAdaptive / agg in-tier pick.
	Adaptive *AdaptiveSample
}

// Strategy names the subset of executor routing that Select implements.
type Strategy string

const (
	StrategyPriority    Strategy = "priority"     // Priority desc, InFlight asc
	StrategyLeastBusy   Strategy = "least_busy"   // fewest InFlight; ties rotate from LastID
	StrategyFillFirst   Strategy = "fill_first"   // Priority desc, then ID asc
	StrategyRoundRobin  Strategy = "round_robin"  // successor of LastID (ID-sorted)
	StrategyWRR         Strategy = "wrr"          // smooth WRR; uniform → round_robin
	StrategyFEFO        Strategy = "fefo"         // earliest billing day per family, then RR
	StrategyAdaptive    Strategy = "adaptive"     // AdaptivePickWeighted (roll in State)
	StrategyAggPriority Strategy = "agg_priority" // lowest AggPriority tier, then adaptive
)

// fefoBillingUTCOffsetSeconds matches executor: WorkBuddy CycleEndTime is UTC+8.
const fefoBillingUTCOffsetSeconds = 8 * 60 * 60

// Query is a route selection query.
type Query struct {
	Provider string
	Region   string
	Model    string
	Prefer   string
	Strategy Strategy
}

// State carries rotation cursors for strategies that are not pure functions of
// the candidate snapshot. Counters is mutated by StrategyWRR (smooth WRR).
// LatchRegion is the previous region affinity; when empty on a multi-region
// single-provider set, SelectStateful latches the largest region (Pool parity).
type State struct {
	LastID       string
	Counters     map[string]int64
	LatchRegion  string
	AdaptiveRoll float64 // [0,1) for StrategyAdaptive / StrategyAggPriority
}

// Select picks the best ready candidate. Prefer pin short-circuits when the
// pinned account is ready/open/has-model. Stateful strategies (WRR / RR) need
// SelectStateful; calling Select with those strategies uses a zero State.
//
// Adaptive / agg-priority need State.AdaptiveRoll for replayable picks.
func Select(q Query, items []Candidate) (Candidate, error) {
	return SelectStateful(q, items, nil)
}

// SelectStateful is Select with an optional rotation State.
func SelectStateful(q Query, items []Candidate, st *State) (Candidate, error) {
	// Aggregation priority ignores a Prefer pin outside the top canvas tier;
	// prefer is applied after tier narrow instead.
	if q.Prefer != "" && q.Strategy != StrategyAggPriority {
		for _, it := range items {
			if it.ID == q.Prefer && candidateAdmissible(it) {
				return it, nil
			}
		}
	}
	cands := filterCandidates(q, items)
	if len(cands) == 0 {
		return Candidate{}, fmt.Errorf("no routable account for provider=%s model=%s", q.Provider, q.Model)
	}
	if q.Region == "" {
		cands = applyRegionLatch(cands, st)
	}
	if len(cands) == 0 {
		return Candidate{}, fmt.Errorf("no routable account for provider=%s model=%s", q.Provider, q.Model)
	}
	switch q.Strategy {
	case StrategyLeastBusy:
		return pickLeastBusy(cands, st), nil
	case StrategyFillFirst:
		return pickBest(cands, StrategyFillFirst), nil
	case StrategyRoundRobin:
		return pickRoundRobin(cands, st), nil
	case StrategyWRR:
		if picked, ok := pickSmoothWRR(cands, st); ok {
			return picked, nil
		}
		return pickRoundRobin(cands, st), nil
	case StrategyFEFO:
		return pickFEFO(cands, st), nil
	case StrategyAdaptive:
		return AdaptivePickWeighted(cands, stateLastID(st), stateRoll(st)), nil
	case StrategyAggPriority:
		tier := topAggPriorityTier(cands)
		if q.Prefer != "" {
			for _, it := range tier {
				if it.ID == q.Prefer {
					return it, nil
				}
			}
		}
		return AdaptivePickWeighted(tier, stateLastID(st), stateRoll(st)), nil
	default:
		return pickBest(cands, StrategyPriority), nil
	}
}

func stateLastID(st *State) string {
	if st == nil {
		return ""
	}
	return st.LastID
}

func stateRoll(st *State) float64 {
	if st == nil {
		return 0
	}
	return st.AdaptiveRoll
}

// topAggPriorityTier keeps the contiguous lowest AggPriority group (canvas
// seat order). cands should already be sorted by (AggPriority asc, ID asc).
func topAggPriorityTier(cands []Candidate) []Candidate {
	if len(cands) == 0 {
		return cands
	}
	// filterCandidates owns ordering; regional filtering preserves it.
	top := cands[0].AggPriority
	end := 1
	for end < len(cands) && cands[end].AggPriority == top {
		end++
	}
	return cands[:end]
}

// candidateOrderedBefore is the order a strategy consumes candidates in:
// (AggPriority asc, ID asc) for canvas priority so the top tier is a contiguous
// prefix, plain ID order for every other strategy.
func candidateOrderedBefore(strategy Strategy, prev, next *Candidate) bool {
	if strategy == StrategyAggPriority && prev.AggPriority != next.AggPriority {
		return prev.AggPriority < next.AggPriority
	}
	return prev.ID < next.ID
}

func filterCandidates(q Query, items []Candidate) []Candidate {
	// Fast path: when every input is admissible and already in the order the
	// strategy consumes (the executor Pool projects pre-filtered, ordered
	// candidates), return the input slice directly instead of copying and
	// re-sorting on every pick.
	allMatch := true
	sorted := true
	for i := range items {
		it := &items[i]
		if !candidateAdmissible(*it) ||
			(q.Provider != "" && !strings.EqualFold(it.Provider, q.Provider)) ||
			(q.Region != "" && !strings.EqualFold(it.Region, q.Region)) ||
			(it.MaxInFlight > 0 && it.InFlight >= it.MaxInFlight) {
			allMatch = false
			break
		}
		if i > 0 && candidateOrderedBefore(q.Strategy, it, &items[i-1]) {
			sorted = false
		}
	}
	if allMatch {
		if sorted {
			return items
		}
		out := make([]Candidate, len(items))
		copy(out, items)
		sort.Slice(out, func(i, j int) bool { return candidateOrderedBefore(q.Strategy, &out[i], &out[j]) })
		return out
	}
	out := make([]Candidate, 0, len(items))
	for _, it := range items {
		if !candidateAdmissible(it) {
			continue
		}
		if q.Provider != "" && !strings.EqualFold(it.Provider, q.Provider) {
			continue
		}
		if q.Region != "" && !strings.EqualFold(it.Region, q.Region) {
			continue
		}
		if it.MaxInFlight > 0 && it.InFlight >= it.MaxInFlight {
			continue
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return candidateOrderedBefore(q.Strategy, &out[i], &out[j]) })
	return out
}

func pickBest(cands []Candidate, strategy Strategy) Candidate {
	best := cands[0]
	for _, it := range cands[1:] {
		if betterCandidate(strategy, it, best) {
			best = it
		}
	}
	return best
}

func pickRoundRobin(cands []Candidate, st *State) Candidate {
	lastID := ""
	if st != nil {
		lastID = st.LastID
	}
	idx := successorIndex(cands, lastID)
	return cands[idx]
}

// pickFEFO keeps the common single-family route allocation-free. The older
// narrowFEFO helpers build a survivor slice, which is useful for the general
// multi-family case but unnecessary when the route has one provider family.
// Candidates are already ID-sorted by filterCandidates, so the successor can
// be found with one scan over the qualifying entries.
func pickFEFO(cands []Candidate, st *State) Candidate {
	if len(cands) < 2 {
		return cands[0]
	}
	firstFamily := providerFamily(cands[0])
	for _, it := range cands[1:] {
		if providerFamily(it) != firstFamily {
			return pickRoundRobin(narrowFEFO(cands), st)
		}
	}

	hasKnownDay := false
	var minDay int64
	for _, it := range cands {
		if it.FEFOExpiry <= 0 {
			continue
		}
		day := fefoCreditDay(it.FEFOExpiry)
		if !hasKnownDay || day < minDay {
			minDay = day
			hasKnownDay = true
		}
	}

	anySignal := false
	for _, it := range cands {
		if (!hasKnownDay || (it.FEFOExpiry > 0 && fefoCreditDay(it.FEFOExpiry) == minDay)) &&
			(it.FEFORemainingKnown || it.FEFOResetAt > 0) {
			anySignal = true
			break
		}
	}

	useReset := false
	var minReset int64
	if anySignal {
		remainingKnown := true
		remainingSet := false
		equalRemaining := true
		resetKnown := true
		var remaining float64
		changed := false
		for _, it := range cands {
			if hasKnownDay && (it.FEFOExpiry <= 0 || fefoCreditDay(it.FEFOExpiry) != minDay) {
				continue
			}
			if !it.FEFORemainingKnown {
				remainingKnown = false
				equalRemaining = false
			} else if !remainingSet {
				remaining = it.FEFORemaining
				remainingSet = true
			} else if !sameFEFORemaining(remaining, it.FEFORemaining) {
				equalRemaining = false
			}
			if it.FEFOResetAt <= 0 {
				resetKnown = false
			} else if minReset == 0 {
				minReset = it.FEFOResetAt
			} else if it.FEFOResetAt < minReset {
				minReset = it.FEFOResetAt
				changed = true
			} else if it.FEFOResetAt > minReset {
				changed = true
			}
		}
		useReset = remainingKnown && equalRemaining && resetKnown && changed && minReset > 0
	}

	lastID := stateLastID(st)
	var first Candidate
	found := false
	for _, it := range cands {
		if (hasKnownDay && (it.FEFOExpiry <= 0 || fefoCreditDay(it.FEFOExpiry) != minDay)) ||
			(useReset && it.FEFOResetAt != minReset) {
			continue
		}
		if !found {
			first = it
			found = true
		}
		if lastID == "" || it.ID > lastID {
			return it
		}
	}
	if found {
		return first
	}
	return cands[0]
}

// pickLeastBusy is the only least-busy implementation: the pool's live pick
// runs this through SelectStateful. Minimum InFlight wins, ties rotate from
// LastID among the ID-sorted candidate set.
func pickLeastBusy(cands []Candidate, st *State) Candidate {
	minInFlight := cands[0].InFlight
	for _, it := range cands[1:] {
		if it.InFlight < minInFlight {
			minInFlight = it.InFlight
		}
	}
	lastID := ""
	if st != nil {
		lastID = st.LastID
	}
	first := -1
	for i, it := range cands {
		if it.InFlight != minInFlight {
			continue
		}
		if first < 0 {
			first = i
		}
		if lastID == "" || it.ID > lastID {
			return it
		}
	}
	return cands[first]
}

func successorIndex(cands []Candidate, lastID string) int {
	if lastID == "" {
		return 0
	}
	index := sort.Search(len(cands), func(i int) bool { return cands[i].ID > lastID })
	if index >= len(cands) {
		return 0
	}
	return index
}

// pickSmoothWRR is the only smooth weighted round-robin implementation: the
// pool's live pick runs this through SelectStateful. Returns ok=false when every
// candidate shares one weight (caller falls back to round-robin).
func pickSmoothWRR(cands []Candidate, st *State) (Candidate, bool) {
	if len(cands) == 0 {
		return Candidate{}, false
	}
	total := int64(0)
	uniform := true
	first := cands[0].Priority
	for _, it := range cands {
		w := int64(it.Priority)
		total += w
		if it.Priority != first {
			uniform = false
		}
	}
	if uniform || total <= 0 {
		return Candidate{}, false
	}
	if st == nil {
		st = &State{}
	}
	if st.Counters == nil {
		st.Counters = map[string]int64{}
	}
	best := -1
	var bestCurrent int64
	for i, it := range cands {
		current := st.Counters[it.ID] + int64(it.Priority)
		st.Counters[it.ID] = current
		if best < 0 || current > bestCurrent {
			best = i
			bestCurrent = current
		}
	}
	if best < 0 {
		return Candidate{}, false
	}
	st.Counters[cands[best].ID] -= total
	return cands[best], true
}

func candidateAdmissible(it Candidate) bool {
	return it.Ready && it.DownUntilOK && it.HasModel && !it.ScheduleClosed
}

func applyRegionLatch(cands []Candidate, st *State) []Candidate {
	crossProvider, single, firstRegion := candidateRegionShape(cands)
	if crossProvider {
		return cands
	}
	if single {
		if st != nil && st.LatchRegion == "" {
			st.LatchRegion = firstRegion
		}
		return cands
	}
	prev := ""
	if st != nil {
		prev = st.LatchRegion
	}
	if prev != "" {
		filtered := filterRegion(cands, prev)
		if len(filtered) > 0 && !regionLatchStale(cands, len(filtered)) {
			return filtered
		}
	}
	preferred := largestRegion(cands)
	if preferred == "" {
		return cands
	}
	if st != nil {
		st.LatchRegion = preferred
	}
	return filterRegion(cands, preferred)
}

func candidateRegionShape(cands []Candidate) (crossProvider, singleRegion bool, firstRegion string) {
	if len(cands) == 0 {
		return false, true, ""
	}
	firstProvider := normalizeLowerTrimmed(cands[0].Provider)
	firstRegion = normRegion(cands[0].Region)
	singleRegion = true
	for _, it := range cands[1:] {
		if !crossProvider && normalizeLowerTrimmed(it.Provider) != firstProvider {
			crossProvider = true
		}
		if singleRegion && normRegion(it.Region) != firstRegion {
			singleRegion = false
		}
		if crossProvider && !singleRegion {
			break
		}
	}
	return crossProvider, singleRegion, firstRegion
}

func normRegion(region string) string {
	r := normalizeLowerTrimmed(region)
	if r == "" || r == "gl" {
		return "global"
	}
	return r
}

func normalizeLowerTrimmed(value string) string {
	canonical := true
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= 0x80 || (c >= 'A' && c <= 'Z') {
			canonical = false
			break
		}
		switch c {
		case ' ', '\t', '\n', '\v', '\f', '\r':
			canonical = false
		}
		if !canonical {
			break
		}
	}
	if canonical {
		return value
	}
	return strings.ToLower(strings.TrimSpace(value))
}

func filterRegion(cands []Candidate, region string) []Candidate {
	want := normRegion(region)
	out := make([]Candidate, 0, len(cands))
	for _, it := range cands {
		if normRegion(it.Region) == want {
			out = append(out, it)
		}
	}
	return out
}

func largestRegion(cands []Candidate) string {
	counts := map[string]int{}
	for _, it := range cands {
		counts[normRegion(it.Region)]++
	}
	best, n := "", 0
	for r, c := range counts {
		if c > n || (c == n && (best == "" || r < best)) {
			best, n = r, c
		}
	}
	return best
}

func regionLatchStale(cands []Candidate, latchedCount int) bool {
	return latchedCount*2 < regionMaxCount(cands)
}

func regionMaxCount(cands []Candidate) int {
	counts := map[string]int{}
	max := 0
	for _, it := range cands {
		r := normRegion(it.Region)
		counts[r]++
		if counts[r] > max {
			max = counts[r]
		}
	}
	return max
}

func providerFamily(it Candidate) string {
	if it.ProviderFamily != "" {
		return normalizeLowerTrimmed(it.ProviderFamily)
	}
	return normalizeLowerTrimmed(it.Provider)
}

func fefoCreditDay(expiry int64) int64 {
	return (expiry + fefoBillingUTCOffsetSeconds) / (24 * 60 * 60)
}

// narrowFEFO keeps each provider family's earliest billing-day accounts and
// then uses a real quota-window reset time only as a conservative tie-break
// when every surviving peer has the same known remaining amount.
func narrowFEFO(cands []Candidate) []Candidate {
	return narrowFEFOByReset(narrowFEFOByDay(cands))
}

func narrowFEFOByDay(cands []Candidate) []Candidate {
	if len(cands) < 2 {
		return cands
	}
	// Fast path: a single provider family (the common single-provider route)
	// needs no maps; find the earliest billing day, then copy only survivors
	// into an exact-size slice.
	firstFamily := providerFamily(cands[0])
	singleFamily := true
	for _, it := range cands[1:] {
		if providerFamily(it) != firstFamily {
			singleFamily = false
			break
		}
	}
	if singleFamily {
		hasKnown := false
		var minDay int64
		for _, it := range cands {
			if it.FEFOExpiry <= 0 {
				continue
			}
			day := fefoCreditDay(it.FEFOExpiry)
			if !hasKnown || day < minDay {
				minDay = day
				hasKnown = true
			}
		}
		if !hasKnown {
			return cands
		}
		count := 0
		for _, it := range cands {
			if it.FEFOExpiry > 0 && fefoCreditDay(it.FEFOExpiry) == minDay {
				count++
			}
		}
		if count == 0 {
			return cands
		}
		out := make([]Candidate, 0, count)
		for _, it := range cands {
			if it.FEFOExpiry > 0 && fefoCreditDay(it.FEFOExpiry) == minDay {
				out = append(out, it)
			}
		}
		return out
	}
	minDay := map[string]int64{}
	known := map[string]bool{}
	for _, it := range cands {
		if it.FEFOExpiry <= 0 {
			continue
		}
		family := providerFamily(it)
		day := fefoCreditDay(it.FEFOExpiry)
		if !known[family] || day < minDay[family] {
			minDay[family] = day
			known[family] = true
		}
	}
	if len(known) == 0 {
		return cands
	}
	out := make([]Candidate, 0, len(cands))
	for _, it := range cands {
		family := providerFamily(it)
		if !known[family] {
			out = append(out, it)
			continue
		}
		if it.FEFOExpiry > 0 && fefoCreditDay(it.FEFOExpiry) == minDay[family] {
			out = append(out, it)
		}
	}
	if len(out) == 0 {
		return cands
	}
	return out
}

type fefoResetGroup struct {
	remaining      float64
	remainingKnown bool
	equalRemaining bool
	resetKnown     bool
	minReset       int64
	changed        bool
}

// narrowFEFOByReset applies the quota-window reset dimension only when it is
// fully observed: every candidate in the family must have a known remaining
// value, all values must be equal, and every candidate must report a future
// reset. A missing field leaves the existing FEFO/round-robin behavior alone.
func narrowFEFOByReset(cands []Candidate) []Candidate {
	if len(cands) < 2 {
		return cands
	}
	// Without any reported remaining/reset signal the dimension cannot narrow
	// anything; skip the grouping maps entirely.
	anySignal := false
	for _, it := range cands {
		if it.FEFORemainingKnown || it.FEFOResetAt > 0 {
			anySignal = true
			break
		}
	}
	if !anySignal {
		return cands
	}
	groups := make(map[string]*fefoResetGroup, 4)
	for _, it := range cands {
		family := providerFamily(it)
		g := groups[family]
		if g == nil {
			g = &fefoResetGroup{
				remaining:      it.FEFORemaining,
				remainingKnown: it.FEFORemainingKnown,
				equalRemaining: true,
				resetKnown:     it.FEFOResetAt > 0,
				minReset:       it.FEFOResetAt,
			}
			groups[family] = g
			continue
		}
		if !it.FEFORemainingKnown || !g.remainingKnown || !sameFEFORemaining(g.remaining, it.FEFORemaining) {
			g.equalRemaining = false
		}
		if it.FEFOResetAt <= 0 {
			g.resetKnown = false
		} else if g.minReset == 0 {
			g.minReset = it.FEFOResetAt
		} else if it.FEFOResetAt < g.minReset {
			g.minReset = it.FEFOResetAt
			g.changed = true
		} else if it.FEFOResetAt > g.minReset {
			g.changed = true
		}
	}
	eligible := map[string]bool{}
	for family, g := range groups {
		if g.remainingKnown && g.equalRemaining && g.resetKnown && g.changed && g.minReset > 0 {
			eligible[family] = true
		}
	}
	if len(eligible) == 0 {
		return cands
	}
	out := make([]Candidate, 0, len(cands))
	for _, it := range cands {
		family := providerFamily(it)
		if eligible[family] && it.FEFOResetAt != groups[family].minReset {
			continue
		}
		out = append(out, it)
	}
	if len(out) == 0 {
		return cands
	}
	return out
}

func sameFEFORemaining(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) || math.IsInf(a, 0) || math.IsInf(b, 0) {
		return false
	}
	scale := math.Max(1, math.Max(math.Abs(a), math.Abs(b)))
	return math.Abs(a-b) <= 1e-9*scale
}

func betterCandidate(strategy Strategy, cand, best Candidate) bool {
	switch strategy {
	case StrategyFillFirst:
		if cand.Priority != best.Priority {
			return cand.Priority > best.Priority
		}
		return cand.ID < best.ID
	default:
		if cand.Priority != best.Priority {
			return cand.Priority > best.Priority
		}
		return cand.InFlight < best.InFlight
	}
}
