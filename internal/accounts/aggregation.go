package accounts

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// AggregationStrategy is the routing strategy for one logical aggregation
// model. It reuses the existing routing strategy vocabulary plus an explicit
// "priority" mode that walks members in their configured order.
type AggregationStrategy string

const (
	// AggregationPriority (wire) is ordered member failover. Alias: "ordered".
	AggregationPriority AggregationStrategy = "priority"
	AggregationOrdered  AggregationStrategy = "ordered"
	// AggregationRoundRobin is a legacy alias; normalize to weighted-round-robin.
	AggregationRoundRobin         AggregationStrategy = "round-robin"
	AggregationBalanced           AggregationStrategy = AggregationStrategy(RoutingStrategyBalanced)
	AggregationFillFirst          AggregationStrategy = "fill-first"
	AggregationPrimary            AggregationStrategy = AggregationStrategy(RoutingStrategyPrimary)
	AggregationWeightedRoundRobin AggregationStrategy = AggregationStrategy(RoutingStrategyWeightedRoundRobin)
	AggregationFEFOStrategy       AggregationStrategy = "fefo"
	AggregationLeastBusy          AggregationStrategy = AggregationStrategy(RoutingStrategyLeastBusy)
	AggregationAdaptive           AggregationStrategy = AggregationStrategy(RoutingStrategyAdaptive)
)

const (
	MaxAggregationMembers = 128
	MaxAggregationNameLen = 128
)

// AggregationMember binds one real model behind a logical model ID.
// Provider/region/model together identify a concrete upstream model. When
// AccountID is set, the member is a deployment pinned to that account; empty
// AccountID keeps the legacy provider-wide pool behavior.
type AggregationMember struct {
	ID        int64  `json:"id,omitempty"`
	Provider  string `json:"provider"`
	Region    string `json:"region,omitempty"`
	Model     string `json:"model"`
	AccountID string `json:"account_id,omitempty"`
	Priority  int    `json:"priority"`
	Weight    int    `json:"weight"`
	// SeatGroup is the authoring canvas seat card this member belongs to. One
	// card may expand into several account members (checked accounts), so the
	// group keeps them together for strict first-seat locking. It is derived at
	// compile time only: never persisted to aggregation_members and never
	// serialized to the console API. Zero means an ungrouped legacy member list.
	SeatGroup int `json:"-"`
}

type Aggregation struct {
	ID             string              `json:"id"`
	Name           string              `json:"name"`
	Enabled        bool                `json:"enabled"`
	Strategy       AggregationStrategy `json:"strategy"`
	AllowFallbacks bool                `json:"allow_fallbacks"`
	MaxAttempts    int                 `json:"max_attempts"`
	// ContextLength overrides the context window advertised for the logical
	// model. Zero keeps the conservative value derived from the members.
	ContextLength int `json:"context_length,omitempty"`
	// MaxOutputTokens overrides the largest output advertised for the logical
	// model. Zero keeps the members' conservative value.
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
	// ReasoningOptions pins the reasoning levels the logical model advertises.
	// Empty keeps the intersection of the members' declared levels.
	ReasoningOptions []string `json:"reasoning_options,omitempty"`
	// ReasoningEffort is the default reasoning level advertised for the logical
	// model. It is a default only: a client may still request any other level.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// Document is the pipeline authoring JSON. Empty means the member list is
	// the whole route, which is how aggregations saved before pipelines behave.
	Document  string              `json:"document,omitempty"`
	Members   []AggregationMember `json:"members"`
	CreatedAt time.Time           `json:"created_at"`
	UpdatedAt time.Time           `json:"updated_at"`
}

type CreateAggregation struct {
	ID               string
	Name             string
	Enabled          bool
	Strategy         AggregationStrategy
	AllowFallbacks   bool
	MaxAttempts      int
	ContextLength    int
	MaxOutputTokens  int
	ReasoningOptions []string
	ReasoningEffort  string
	Document         string
	Members          []AggregationMember
}

type UpdateAggregation struct {
	Name             *string
	Enabled          *bool
	Strategy         *AggregationStrategy
	AllowFallbacks   *bool
	MaxAttempts      *int
	ContextLength    *int
	MaxOutputTokens  *int
	ReasoningOptions *[]string
	ReasoningEffort  *string
	Document         *string
	Members          *[]AggregationMember
}

// NormalizeAggregationStrategy keeps the per-model strategy inside the
// supported set. Unknown values fall back to weighted-round-robin (balanced).
//
// priority/ordered is aggregation-only (member order). Every other value
// matches the global account routing vocabulary so an override switch can
// swap between them without inventing a second strategy dialect.
func NormalizeAggregationStrategy(value string) AggregationStrategy {
	raw := strings.ToLower(strings.TrimSpace(value))
	switch AggregationStrategy(raw) {
	case AggregationPriority, AggregationOrdered:
		return AggregationPriority
	case AggregationFillFirst, AggregationPrimary:
		return AggregationFillFirst
	case AggregationWeightedRoundRobin, AggregationBalanced, AggregationRoundRobin:
		return AggregationWeightedRoundRobin
	case AggregationFEFOStrategy:
		return AggregationFEFOStrategy
	case AggregationLeastBusy:
		return AggregationLeastBusy
	case AggregationAdaptive:
		return AggregationAdaptive
	default:
		return AggregationWeightedRoundRobin
	}
}

// MigrateAggregationStrategy rewrites removed stored values onto the hard-cut
// set. least/most-quota-first become fefo; round-robin becomes balanced.
func MigrateAggregationStrategy(value string) AggregationStrategy {
	raw := strings.ToLower(strings.TrimSpace(value))
	switch raw {
	case legacyRoutingLeastQuotaFirst, legacyRoutingMostQuotaFirst:
		return AggregationFEFOStrategy
	case "":
		return AggregationWeightedRoundRobin
	default:
		return NormalizeAggregationStrategy(raw)
	}
}

// ParseAggregationStrategyInput accepts create/update API input. Removed
// quota-first names and unknown values are rejected.
func ParseAggregationStrategyInput(value string) (AggregationStrategy, bool) {
	raw := strings.ToLower(strings.TrimSpace(value))
	switch AggregationStrategy(raw) {
	case AggregationPriority, AggregationOrdered,
		AggregationRoundRobin, AggregationBalanced, AggregationWeightedRoundRobin,
		AggregationPrimary, AggregationFillFirst,
		AggregationFEFOStrategy, AggregationLeastBusy, AggregationAdaptive:
		return NormalizeAggregationStrategy(raw), true
	default:
		return "", false
	}
}

// BareAggregationModel strips a provider or provider-region prefix that
// belongs to this member. A foreign prefix stays intact.
func BareAggregationModel(provider, region, model string) string {
	return normalizeAggregationModel(provider, region, model)
}

// normalizeAggregationModel stores the concrete upstream model without the
// provider or provider-region prefix a client-facing model list may have
// added. A foreign prefix, including Command's org-scoped ids, stays intact.
// An empty provider does not inherit the qoder default, so an unnamed member
// cannot strip a qoder/ prefix by accident.

func normalizeAggregationModel(provider, region, model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	first, rest, found := strings.Cut(model, "/")
	if !found {
		return model
	}
	candidate := strings.ToLower(strings.TrimSpace(first))
	raw := strings.ToLower(strings.TrimSpace(provider))
	if raw == "" || strings.TrimSpace(rest) == "" {
		return model
	}
	family := NormalizeProviderFamily(raw)
	names := []string{family}
	if raw != family {
		names = append(names, raw)
	}
	region = strings.ToLower(strings.TrimSpace(region))
	for _, name := range names {
		if name == "" {
			continue
		}
		if candidate == name || (region != "" && candidate == name+"-"+region) {
			return strings.TrimSpace(rest)
		}
	}
	return model
}

// NormalizeAggregationMembers validates and canonicalizes aggregation members
// for CollectPipeline / store writes.
func NormalizeAggregationMembers(members []AggregationMember) ([]AggregationMember, error) {
	return normalizeAggregationMembers(members)
}

func normalizeAggregationMembers(members []AggregationMember) ([]AggregationMember, error) {
	if len(members) == 0 {
		return nil, fmt.Errorf("aggregation requires at least one member")
	}
	if len(members) > MaxAggregationMembers {
		return nil, fmt.Errorf("aggregation has too many members (max %d)", MaxAggregationMembers)
	}
	out := make([]AggregationMember, 0, len(members))
	seen := map[string]struct{}{}
	for _, member := range members {
		rawProvider := strings.TrimSpace(member.Provider)
		if rawProvider == "" {
			return nil, fmt.Errorf("aggregation member requires provider and model")
		}
		provider := NormalizeProviderFamily(rawProvider)
		rawRegion := strings.TrimSpace(member.Region)
		model := BareAggregationModel(rawProvider, rawRegion, member.Model)
		region := strings.ToLower(rawRegion)
		if region != "" {
			region = NormalizeRegion(region)
		}
		accountID := strings.TrimSpace(member.AccountID)
		if provider == "" || model == "" {
			return nil, fmt.Errorf("aggregation member requires provider and model")
		}
		if len(accountID) > 256 {
			return nil, fmt.Errorf("aggregation member account id is too long")
		}
		weight := member.Weight
		if weight <= 0 {
			weight = 100
		}
		if weight > 1_000_000 {
			weight = 1_000_000
		}
		priority := member.Priority
		if priority < 0 {
			priority = 0
		}
		member.Provider = provider
		member.Region = region
		member.Model = model
		member.AccountID = accountID
		member.Weight = weight
		member.Priority = priority
		key := provider + "|" + region + "|" + CanonicalModelID(model) + "|" + accountID
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, member)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("aggregation requires at least one member")
	}
	// Stable deterministic order; index tie-break keeps the saved order stable.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].Model < out[j].Model
	})
	return out, nil
}

func normalizeAggregationMaxAttempts(value int) int {
	// Zero means "try every candidate". A positive value is an explicit
	// operator cap; the hard ceiling keeps a malformed value from turning the
	// request loop unbounded.
	if value <= 0 {
		return 0
	}
	if value > 64 {
		return 64
	}
	return value
}

// reasoningOrderIndex positions a normalized level on the gateway vocabulary so
// the advertised list is deterministic. Unknown levels sort last.
func reasoningOrderIndex(level string) int {
	for index, option := range providers.GatewayReasoningOptions() {
		if option == level {
			return index
		}
	}
	return len(providers.GatewayReasoningOptions())
}

func normalizeAggregationReasoningOptions(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, value := range raw {
		level := providers.NormalizeReasoningLevel(value)
		if level == "" {
			return nil, fmt.Errorf("unsupported reasoning level %q", strings.TrimSpace(value))
		}
		if seen[level] {
			continue
		}
		seen[level] = true
		out = append(out, level)
	}
	sort.Slice(out, func(i, j int) bool {
		return reasoningOrderIndex(out[i]) < reasoningOrderIndex(out[j])
	})
	return out, nil
}

func normalizeAggregationReasoningEffort(raw string, options []string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	level := providers.NormalizeReasoningLevel(raw)
	if level == "" {
		return "", fmt.Errorf("unsupported reasoning effort %q", raw)
	}
	if len(options) == 0 {
		return "", fmt.Errorf("reasoning_effort requires reasoning_options")
	}
	for _, option := range options {
		if option == level {
			return level, nil
		}
	}
	return "", fmt.Errorf("reasoning_effort %q must be one of the configured reasoning options", level)
}

// normalizeAggregationCapabilities validates the logical model's advertised
// capability overrides. Zero/empty values mean "derive from the members", so an
// unspecified aggregation behaves exactly like before this feature.
func normalizeAggregationCapabilities(contextLength, maxOutput int, options []string, effort string) (int, int, []string, string, error) {
	if contextLength < 0 || contextLength > 4_000_000 || (contextLength > 0 && contextLength < 1024) {
		return 0, 0, nil, "", fmt.Errorf("aggregation context_length must be 0 or between 1024 and 4000000")
	}
	if maxOutput < 0 || maxOutput > 4_000_000 || (maxOutput > 0 && maxOutput < 1024) {
		return 0, 0, nil, "", fmt.Errorf("aggregation max_output_tokens must be 0 or between 1024 and 4000000")
	}
	if contextLength > 0 && maxOutput > contextLength {
		return 0, 0, nil, "", fmt.Errorf("aggregation max_output_tokens must not exceed context_length")
	}
	normalizedOptions, err := normalizeAggregationReasoningOptions(options)
	if err != nil {
		return 0, 0, nil, "", err
	}
	normalizedEffort, err := normalizeAggregationReasoningEffort(effort, normalizedOptions)
	if err != nil {
		return 0, 0, nil, "", err
	}
	return contextLength, maxOutput, normalizedOptions, normalizedEffort, nil
}

func PrepareCreateAggregation(input CreateAggregation) (CreateAggregation, error) {
	id := strings.ToLower(strings.TrimSpace(input.ID))
	if !validAggregationID(id) {
		return CreateAggregation{}, fmt.Errorf("aggregation id required (lowercase letters, digits, '-' and '/')")
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = id
	}
	if len(name) > MaxAggregationNameLen {
		return CreateAggregation{}, fmt.Errorf("aggregation name too long")
	}
	var members []AggregationMember
	if strings.TrimSpace(input.Document) == "" {
		normalized, err := normalizeAggregationMembers(input.Members)
		if err != nil {
			return CreateAggregation{}, err
		}
		members = normalized
	}
	contextLength, maxOutput, options, effort, err := normalizeAggregationCapabilities(
		input.ContextLength, input.MaxOutputTokens, input.ReasoningOptions, input.ReasoningEffort,
	)
	if err != nil {
		return CreateAggregation{}, err
	}
	strategy, ok := ParseAggregationStrategyInput(string(input.Strategy))
	if !ok {
		if strings.TrimSpace(string(input.Strategy)) == "" {
			strategy = AggregationWeightedRoundRobin
		} else {
			return CreateAggregation{}, fmt.Errorf("strategy must be priority, weighted-round-robin, fill-first, fefo, least-busy, or adaptive")
		}
	}
	return CreateAggregation{
		ID:               id,
		Name:             name,
		Enabled:          input.Enabled,
		Strategy:         strategy,
		AllowFallbacks:   input.AllowFallbacks,
		MaxAttempts:      normalizeAggregationMaxAttempts(input.MaxAttempts),
		ContextLength:    contextLength,
		MaxOutputTokens:  maxOutput,
		ReasoningOptions: options,
		ReasoningEffort:  effort,
		Document:         strings.TrimSpace(input.Document),
		Members:          members,
	}, nil
}

func ApplyAggregationUpdate(current Aggregation, input UpdateAggregation) (Aggregation, error) {
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if name == "" || len(name) > MaxAggregationNameLen {
			return Aggregation{}, fmt.Errorf("invalid aggregation name")
		}
		current.Name = name
	}
	if input.Enabled != nil {
		current.Enabled = *input.Enabled
	}
	if input.Strategy != nil {
		strategy, ok := ParseAggregationStrategyInput(string(*input.Strategy))
		if !ok {
			return Aggregation{}, fmt.Errorf("strategy must be priority, weighted-round-robin, fill-first, fefo, least-busy, or adaptive")
		}
		current.Strategy = strategy
	}
	if input.AllowFallbacks != nil {
		current.AllowFallbacks = *input.AllowFallbacks
	}
	if input.MaxAttempts != nil {
		current.MaxAttempts = normalizeAggregationMaxAttempts(*input.MaxAttempts)
	}
	if input.ContextLength != nil {
		current.ContextLength = *input.ContextLength
	}
	if input.MaxOutputTokens != nil {
		current.MaxOutputTokens = *input.MaxOutputTokens
	}
	if input.ReasoningOptions != nil {
		current.ReasoningOptions = *input.ReasoningOptions
	}
	if input.ReasoningEffort != nil {
		current.ReasoningEffort = *input.ReasoningEffort
	}
	if input.Document != nil {
		current.Document = strings.TrimSpace(*input.Document)
	}
	if input.Members != nil && strings.TrimSpace(current.Document) == "" {
		members, err := normalizeAggregationMembers(*input.Members)
		if err != nil {
			return Aggregation{}, err
		}
		current.Members = members
	}
	contextLength, maxOutput, options, effort, err := normalizeAggregationCapabilities(
		current.ContextLength, current.MaxOutputTokens, current.ReasoningOptions, current.ReasoningEffort,
	)
	if err != nil {
		return Aggregation{}, err
	}
	current.ContextLength = contextLength
	current.MaxOutputTokens = maxOutput
	current.ReasoningOptions = options
	current.ReasoningEffort = effort
	return current, nil
}

func validAggregationID(id string) bool {
	if id == "" || len(id) > MaxAggregationNameLen {
		return false
	}
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '/' {
			continue
		}
		return false
	}
	return true
}
