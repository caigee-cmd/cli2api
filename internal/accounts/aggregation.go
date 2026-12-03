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
	AggregationPriority        AggregationStrategy = "priority"
	AggregationRoundRobin      AggregationStrategy = "round-robin"
	AggregationFillFirst       AggregationStrategy = "fill-first"
	AggregationFEFOStrategy    AggregationStrategy = "fefo"
	AggregationLeastQuotaFirst AggregationStrategy = RoutingStrategyLeastQuotaFirst
	AggregationMostQuotaFirst  AggregationStrategy = RoutingStrategyMostQuotaFirst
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

// NormalizeAggregationStrategy keeps the per-model strategy inside the four
// supported values. Unknown values fall back to round-robin, the default that
// spreads traffic evenly across the members of a logical model.
func NormalizeAggregationStrategy(value string) AggregationStrategy {
	switch AggregationStrategy(strings.ToLower(strings.TrimSpace(value))) {
	case AggregationRoundRobin:
		return AggregationRoundRobin
	case AggregationFillFirst:
		return AggregationFillFirst
	case AggregationFEFOStrategy:
		return AggregationFEFOStrategy
	case AggregationPriority:
		return AggregationPriority
	case AggregationLeastQuotaFirst:
		return AggregationLeastQuotaFirst
	case AggregationMostQuotaFirst:
		return AggregationMostQuotaFirst
	default:
		return AggregationRoundRobin
	}
}

// SplitProviderModelPrefix separates the gateway's reserved provider selector
// from a model ID. The remaining model may itself have slash-separated parts.
// Prefixes are case-sensitive; lookup in the registry alone is not.
func SplitProviderModelPrefix(model string) (provider, region, bare string) {
	model = strings.TrimSpace(model)
	prefix, bare, found := strings.Cut(model, "/")
	if !found {
		return "", "", model
	}
	family := func(segment string) string {
		descriptor, ok := providers.Get(segment)
		if ok && (segment == descriptor.ID || segment == "muse") {
			return descriptor.ID
		}
		return ""
	}
	if provider = family(prefix); provider != "" {
		return provider, "", bare
	}
	if i := strings.LastIndexByte(prefix, '-'); i >= 0 {
		switch prefix[i+1:] {
		case "cn":
			region = "cn"
		case "gl":
			region = "global"
		case "auto":
			// No explicit region pin.
		default:
			return "", "", model
		}
		if provider = family(prefix[:i]); provider != "" {
			return provider, region, bare
		}
	}
	return "", "", model
}

// BareAggregationModel strips a provider or provider-region prefix that
// belongs to this member. A foreign prefix stays intact.
func BareAggregationModel(provider, region, model string) string {
	bare, _ := splitAggregationTarget(provider, region, model)
	return bare
}

// splitAggregationTarget recognizes a prefix belonging to the target's own
// provider. A foreign prefix, including Command's org-scoped IDs, stays intact.
// The region result is a hard pin implied by an explicit region qualifier.
func splitAggregationTarget(provider, region, model string) (bare, impliedRegion string) {
	model = strings.TrimSpace(model)
	first, rest, found := strings.Cut(model, "/")
	raw := strings.ToLower(strings.TrimSpace(provider))
	rest = strings.TrimSpace(rest)
	if !found || raw == "" || rest == "" {
		return model, ""
	}
	prefix := strings.ToLower(strings.TrimSpace(first))
	family := NormalizeProviderFamily(raw)
	sameFamily := func(name string) bool {
		return name != "" && NormalizeProviderFamily(name) == family
	}
	if sameFamily(prefix) {
		return rest, ""
	}
	if i := strings.LastIndexByte(prefix, '-'); i >= 0 && sameFamily(prefix[:i]) {
		switch suffix := prefix[i+1:]; suffix {
		case "cn", "gl", "global":
			return rest, NormalizeRegion(suffix)
		case "auto":
			return rest, ""
		default:
			// Legacy explicit region spelling (e.g. opencode-go). Do not
			// infer unrecognized region qualifiers without a matching pin.
			if suffix != "" && suffix == strings.ToLower(strings.TrimSpace(region)) {
				return rest, ""
			}
		}
	}
	return model, ""
}

func normalizeAggregationTarget(provider, region, model string) (bare, targetRegion string, err error) {
	region = strings.ToLower(strings.TrimSpace(region))
	bare = strings.TrimSpace(model)
	// Remove all own-provider wrappers in one pass so serializing and parsing
	// a document again cannot discover a different model or region.
	for {
		next, impliedRegion := splitAggregationTarget(provider, region, bare)
		if next == bare {
			return bare, region, nil
		}
		if impliedRegion != "" {
			if region == "" || region == "auto" {
				region = impliedRegion
			} else if NormalizeRegion(region) != impliedRegion {
				return "", "", fmt.Errorf("model %q specifies region %q, which conflicts with region %q", strings.TrimSpace(model), impliedRegion, region)
			}
		}
		bare = next
	}
}

// normalizeAggregationMembers validates and orders the compatibility member
// list. Normalize targets on flat writes; a pipeline has already normalized
// its own leaves and may contain unchanged flat members from a legacy child.
func normalizeAggregationMembers(members []AggregationMember, normalizeTargets bool) ([]AggregationMember, error) {
	if len(members) == 0 {
		return nil, fmt.Errorf("aggregation requires at least one member")
	}
	if len(members) > MaxAggregationMembers {
		return nil, fmt.Errorf("aggregation has too many members (max %d)", MaxAggregationMembers)
	}
	out := make([]AggregationMember, 0, len(members))
	seen := map[string]struct{}{}
	for _, member := range members {
		provider := strings.ToLower(strings.TrimSpace(member.Provider))
		region := strings.ToLower(strings.TrimSpace(member.Region))
		model := strings.TrimSpace(member.Model)
		accountID := strings.TrimSpace(member.AccountID)
		if provider == "" || model == "" {
			return nil, fmt.Errorf("aggregation member requires provider and model")
		}
		if normalizeTargets {
			var err error
			model, region, err = normalizeAggregationTarget(provider, region, model)
			if err != nil {
				return nil, err
			}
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
	if value <= 0 {
		return 3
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
	if strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") || strings.Contains(id, "//") {
		return CreateAggregation{}, fmt.Errorf("aggregation id must not contain an empty path segment")
	}
	if id == "new" {
		return CreateAggregation{}, fmt.Errorf("aggregation id %q uses a reserved editor path", id)
	}
	if provider, _, _ := SplitProviderModelPrefix(id); provider != "" {
		return CreateAggregation{}, fmt.Errorf("aggregation id %q uses a reserved provider prefix", id)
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
		normalized, err := normalizeAggregationMembers(input.Members, true)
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
	return CreateAggregation{
		ID:               id,
		Name:             name,
		Enabled:          input.Enabled,
		Strategy:         NormalizeAggregationStrategy(string(input.Strategy)),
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
		current.Strategy = NormalizeAggregationStrategy(string(*input.Strategy))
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
		members, err := normalizeAggregationMembers(*input.Members, true)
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
