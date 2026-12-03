package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/toolcall"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type PrepareError struct {
	Status  int
	Code    string
	Message string
}

func (e *PrepareError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

type ModelContextStore interface {
	GetModelContext(ctx context.Context, modelID string) (int, bool, error)
}

type CatalogPreparer interface {
	EnsureModelCatalogs(ctx context.Context, force bool)
}

// AggregationResolver resolves a logical model ID to a read-only snapshot of
// its provider/model members. Implemented by control.Aggregations and injected
// by the gateway. ErrAggregationNotFound means no enabled logical model by
// that ID exists. A known model with no permitted members still resolves, so
// the caller cannot accidentally route to an ordinary model of the same name.
type AggregationResolver interface {
	Resolve(ctx context.Context, id string, allowedProviders map[string]bool) (accounts.Aggregation, error)
}

// aggregationWithCatalog keeps the root and any referenced groups on one
// configuration version, including while the control plane applies an edit.
type aggregationWithCatalog interface {
	ResolveWithCatalog(context.Context, string, map[string]bool) (accounts.Aggregation, map[string]accounts.Aggregation, error)
}

// AggregationCatalog is the compatibility interface for resolvers that do not
// expose a single snapshot. Production preparation uses aggregationWithCatalog.
type AggregationCatalog interface {
	Catalog(ctx context.Context) (map[string]accounts.Aggregation, error)
}

type RequestStarter interface {
	Start(entry accounts.RequestLog)
}

// IdentityAPIKeyID is the console API key id that should be attributed to a
// request, or "" when the caller is not using a named key. Console-key traffic
// stays unattributed so the usage/logs key filter can still show it as one
// bucket.
func IdentityAPIKeyID(identity auth.Identity) string {
	if identity.Kind != auth.KindKey {
		return ""
	}
	return strings.TrimSpace(identity.KeyID)
}

type PrepareInput struct {
	Context           context.Context
	Request           translate.ChatRequest
	NativeRequest     *translate.NativeResponsesRequest
	Identity          auth.Identity
	PreferAccount     string
	SessionHeader     string
	ConversationID    string
	CrossProviderPool bool
	// ModelAggregation lets a key call provider-neutral names even when the
	// cross-provider pool setting is off: account-defined aliases or logical
	// models configured in the model pool.
	ModelAggregation bool
	Now              time.Time
	NewRequestID     func() string
	ModelContexts    ModelContextStore
	Catalogs         CatalogPreparer
	Aggregations     AggregationResolver
	Logs             RequestStarter
	// BeforeSideEffects admits the request after pure validation and before
	// aggregation resolution (which can dispatch a classifier), catalog reads
	// or request logging. A non-nil error stops preparation unchanged.
	BeforeSideEffects func() error
}

// RouteInput is the complete routing snapshot for a prepared request. Empty
// fields are authoritative too: they do not fall back to context values.
type RouteInput struct {
	RequestID        string
	PublicModel      string // Original client-facing name.
	RouteModel       string // Model without its gateway provider/region prefix.
	ProviderFilter   string
	RegionFilter     string
	Prefer           string
	SessionKey       string
	AllowedProviders []string
	AggregatePlan    *AggregatePlan
	// Tooling is the canonical tool declaration for this attempt. A zero
	// request means the client declared no executable tools.
	Tooling toolcall.Request
	// RequireModelAlias prevents an alias-only key from taking another
	// account’s identically named catalog model.
	RequireModelAlias bool
}

// routeInputFromContext adapts legacy executor entry points exactly once,
// including their content-derived session key when no key was supplied.
func routeInputFromContext(ctx context.Context, req translate.ChatRequest, prefer, providerFilter string) RouteInput {
	publicModel := req.Model
	sessionKey := resolveSessionKey(ctx, req)
	regionFilter := regionFilterFromContext(ctx)
	// Keep the old entry point's precedence: an explicit model prefix
	// replaces the corresponding filter; omitted options stay in force.
	if provider, region := ResolveProviderFilter(&req, true); provider != "" {
		providerFilter = provider
		if region != "" {
			regionFilter = region
		}
	}
	return RouteInput{
		RequestID:        RequestIDFromContext(ctx),
		PublicModel:      publicModel,
		RouteModel:       req.Model,
		ProviderFilter:   strings.ToLower(strings.TrimSpace(providerFilter)),
		RegionFilter:     regionFilter,
		Prefer:           strings.TrimSpace(prefer),
		SessionKey:       sessionKey,
		AllowedProviders: append([]string(nil), allowedProvidersFrom(ctx)...),
		AggregatePlan:    aggregatePlanFrom(ctx),
		Tooling:          toolingFromRequest(req),
	}
}

type PreparedRequest struct {
	Context        context.Context
	RequestID      string
	Started        time.Time
	Request        translate.ChatRequest
	NativeRequest  *translate.NativeResponsesRequest
	PublicModel    string
	ProviderFilter string
	Prefer         string
	Route          RouteInput
}

func (e ChatExecutor) Prepare(in PrepareInput) (PreparedRequest, error) {
	if in.Context == nil {
		in.Context = context.Background()
	}
	request := in.Request
	publicModel := request.Model
	if in.NativeRequest != nil {
		publicModel = in.NativeRequest.Model()
		request.Model = publicModel
		request.Stream = in.NativeRequest.Stream()
	}
	if in.ModelAggregation && ProviderPrefix(publicModel) != "" {
		return PreparedRequest{}, aggregationModelRequired()
	}
	if !in.ModelAggregation && RejectsBareModel(publicModel, in.CrossProviderPool) {
		return PreparedRequest{}, &PrepareError{
			Status:  400,
			Code:    "provider_prefix_required",
			Message: "cross-provider model pool is disabled; use a provider-prefixed model ID such as qoder/glm-5.2",
		}
	}

	providerFilter, modelRegion := ResolveProviderFilter(&request, in.CrossProviderPool || in.ModelAggregation)
	if !in.Identity.AllowsProvider(providerFilter) {
		return PreparedRequest{}, providerNotAllowed(providerFilter)
	}
	if in.BeforeSideEffects != nil {
		if err := in.BeforeSideEffects(); err != nil {
			return PreparedRequest{}, err
		}
	}

	// Resolve a logical model exactly once, before selection. An aggregation
	// key accepts only account aliases or logical model names. Verifying these
	// names needs the admitted request to read the catalog and possibly run
	// a classifier, so it comes after the pure model and grant checks above.
	var aggregatePlan *AggregatePlan
	if in.Aggregations != nil && (in.CrossProviderPool || in.ModelAggregation) && providerFilter == "" {
		var err error
		aggregatePlan, err = e.resolveAggregation(in.Context, in.Aggregations, publicModel, in.Identity.AllowedProviders, request)
		if err != nil {
			return PreparedRequest{}, err
		}
	}
	requireModelAlias := in.ModelAggregation && aggregatePlan == nil
	if requireModelAlias && (strings.Contains(publicModel, "/") || !e.servesAggregationAlias(publicModel, in.Identity)) {
		return PreparedRequest{}, aggregationModelRequired()
	}
	prefer := strings.TrimSpace(in.PreferAccount)
	if pinnedProvider := ApplyPinnedProviderFilter(e.Pool, providerFilter, publicModel, prefer); pinnedProvider != providerFilter {
		if !in.Identity.AllowsProvider(pinnedProvider) {
			return PreparedRequest{}, providerNotAllowed(pinnedProvider)
		}
		providerFilter = pinnedProvider
	}
	if in.NativeRequest == nil {
		if err := ApplyModelContextDefaults(in.Context, in.ModelContexts, &request, providerFilter); err != nil {
			return PreparedRequest{}, &PrepareError{Status: 500, Code: "model_setting_failed", Message: err.Error()}
		}
	}
	if in.Catalogs != nil {
		in.Catalogs.EnsureModelCatalogs(in.Context, false)
	}
	newID := in.NewRequestID
	if newID == nil {
		newID = accounts.NewRequestID
	}
	requestID := newID()
	started := in.Now
	if started.IsZero() {
		started = time.Now().UTC()
	} else {
		started = started.UTC()
	}
	requestedReasoning := RequestedReasoningLevel(request)
	if in.NativeRequest != nil {
		if level := providers.NormalizeReasoningLevel(in.NativeRequest.RequestedReasoningEffort()); level != "" {
			requestedReasoning = level
		}
	}
	if requestedReasoning == "" && aggregatePlan != nil && aggregatePlan.ReasoningEffort != "" &&
		!providers.RequestsDisabledThinking(request) {
		// The logical model's configured default fills a request that carried no
		// reasoning intent at all. Each member's adapter still clamps the level
		// to that model's own vocabulary, so the default never invents a level a
		// provider cannot honor; an explicit client level is never overridden.
		level := aggregatePlan.ReasoningEffort
		if in.NativeRequest != nil {
			in.NativeRequest = in.NativeRequest.WithDefaultReasoning(level)
		}
		request.ReasoningEffort = json.RawMessage(strconv.Quote(level))
		requestedReasoning = level
	}
	if in.Logs != nil {
		in.Logs.Start(accounts.RequestLog{
			ID:                  requestID,
			CreatedAt:           started,
			Stream:              request.Stream,
			Status:              accounts.RequestStatusStarted,
			RequestedModel:      firstNonEmpty(publicModel, request.Model),
			RequestedReasoning:  requestedReasoning,
			APIKeyID:            IdentityAPIKeyID(in.Identity),
			MessageCount:        len(request.Messages),
			EmptyMessageIndexes: translate.EmptyMessageIndexes(request.Messages),
			MessageRoles:        translate.MessageRoles(request.Messages),
		})
	}
	effectiveAllow := in.Identity.AllowedProviders
	if aggregatePlan != nil && accounts.IsAggregationOnly(in.Identity.AllowedProviders) {
		// The sentinel grant must not filter real member accounts at the pool
		// layer; membership is already constrained by the resolved plan.
		effectiveAllow = nil
	}
	sessionKey := sessionKeyFor(in.SessionHeader, in.ConversationID, in.Identity, request)
	if sessionKey == "" && in.NativeRequest != nil {
		sessionKey = NativeSessionKeyFor(in.NativeRequest, in.Identity)
	}
	tooling, toolingErr := canonicalTooling(request, in.NativeRequest)
	if toolingErr != nil {
		return PreparedRequest{}, toolingErr
	}
	if tooling.HasTools() && prefer != "" && e.Pool != nil {
		if pinned, found := e.Pool.ByID(prefer); found && !e.itemSupportsTooling(pinned, request.Model, tooling) {
			return PreparedRequest{}, toolCapabilityError(itemProvider(pinned), request.Model, tooling)
		}
	}
	// Sharding is a fallback for requests that have no conversation id and
	// no content seed (a one-shot with no user anchor). It must not replace
	// ContentSessionSeed: that fingerprint already pins one chat to one
	// account, and the shard key drops the first user message, so different
	// chats that share a system prefix would collapse onto one bucket.
	if sessionKey == "" {
		if shard := ShardFallbackKey(in.Identity, request); shard != "" {
			sessionKey = shard
		}
	}
	if requestedReasoning != "" {
		log.Printf("request reasoning request_id=%q model=%q level=%q", requestID, request.Model, requestedReasoning)
	}
	if sessionKey != "" && sessionAffinityDebugOn() {
		source := "content-seed"
		if strings.TrimSpace(in.SessionHeader) != "" {
			source = "header"
		} else if strings.TrimSpace(in.ConversationID) != "" {
			source = "conversation"
		} else if sessionKeyFor("", "", in.Identity, request) == "" && MessageStatShards() > 0 {
			source = "shard"
		}
		log.Printf("session affinity request_id=%q source=%q key=%q model=%q tools=%t msgs=%d",
			requestID, source, shortSessionKey(sessionKey), request.Model, len(request.Tools) > 0, len(request.Messages))
	}
	route := RouteInput{
		RequestID:         requestID,
		PublicModel:       publicModel,
		RouteModel:        request.Model,
		ProviderFilter:    providerFilter,
		RegionFilter:      modelRegion,
		Prefer:            prefer,
		SessionKey:        sessionKey,
		AllowedProviders:  append([]string(nil), effectiveAllow...),
		AggregatePlan:     aggregatePlan,
		RequireModelAlias: requireModelAlias,
		Tooling:           tooling,
	}
	// Request ID and the provider-facing conversation are transport metadata,
	// not a second source of routing constraints.
	ctx := dispatchContext(in.Context, route)
	return PreparedRequest{
		Context:        ctx,
		RequestID:      requestID,
		Started:        started,
		Request:        request,
		NativeRequest:  in.NativeRequest,
		PublicModel:    publicModel,
		ProviderFilter: providerFilter,
		Prefer:         prefer,
		Route:          route,
	}, nil
}

func aggregationModelRequired() *PrepareError {
	return &PrepareError{
		Status:  400,
		Code:    "model_not_aggregated",
		Message: "this API key only accepts its aggregated model names; call /v1/models for the list",
	}
}

func providerNotAllowed(provider string) *PrepareError {
	return &PrepareError{
		Status:  403,
		Code:    "provider_not_allowed",
		Message: "This API key cannot use provider " + provider,
	}
}

// resolveAggregation attempts to resolve a bare public model ID as a logical
// aggregation model. Only a definite absence permits the ordinary route path.
// Provider grants are reduced to a family set used to filter members; an
// empty allowlist means "all providers allowed" (nil map).
func (e ChatExecutor) resolveAggregation(ctx context.Context, resolver AggregationResolver, model string, grants []string, request translate.ChatRequest) (*AggregatePlan, error) {
	allowed := map[string]bool(nil)
	aggregationOnly := accounts.IsAggregationOnly(grants)
	// An aggregation-only key must not filter members by its own sentinel
	// grant (that would drop every real provider). nil means "no member
	// filtering"; the pool-level allowlist is cleared for these requests too.
	if !aggregationOnly && len(grants) > 0 {
		allowed = make(map[string]bool, len(grants))
		for _, entry := range grants {
			// ParseProviderGrant already lowercases and trims; do not pre-fold
			// here so malformed entries keep their strict fail-closed behavior.
			grant, err := accounts.ParseProviderGrant(entry)
			if err != nil || grant.Provider == accounts.AggregationProvider {
				continue
			}
			allowed[grant.Provider] = true
		}
	}
	var (
		agg     accounts.Aggregation
		catalog map[string]accounts.Aggregation
		err     error
	)
	snapshot, hasSnapshot := resolver.(aggregationWithCatalog)
	if hasSnapshot {
		agg, catalog, err = snapshot.ResolveWithCatalog(ctx, model, allowed)
	} else {
		agg, err = resolver.Resolve(ctx, model, allowed)
	}
	if errors.Is(err, accounts.ErrAggregationNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, aggregationUnavailable()
	}
	if strings.TrimSpace(agg.Document) == "" {
		if len(agg.Members) == 0 {
			return nil, &PrepareError{
				Status:  http.StatusBadRequest,
				Code:    "model_not_available",
				Message: "The requested model has no available aggregation members",
			}
		}
		return NewAggregatePlan(agg), nil
	}

	if !hasSnapshot {
		if source, ok := resolver.(AggregationCatalog); ok {
			catalog, err = source.Catalog(ctx)
			if err != nil {
				return nil, aggregationUnavailable()
			}
		}
	}
	text := latestUserText(request)
	// A classifier routes to its own concrete target, never the virtual
	// model's plan or session. Carry the full region-scoped grants, and let
	// the compiler request a label only when it reaches that branch.
	classifierRoute := RouteInput{}
	if !aggregationOnly {
		classifierRoute.AllowedProviders = grants
	}
	classifier := e.intentClassifier(ctx, text, classifierRoute)
	compiled, seats, _, err := accounts.CompilePipelineWithClassifier(agg, catalog, text, allowed, classifier)
	if err != nil || len(compiled.Members) == 0 {
		return nil, aggregationUnavailable()
	}
	plan := NewAggregatePlan(compiled)
	plan.Seats = seats
	return plan, nil
}

func aggregationUnavailable() *PrepareError {
	return &PrepareError{
		Status:  http.StatusServiceUnavailable,
		Code:    "aggregation_unavailable",
		Message: "The requested model could not be resolved through the aggregation catalog",
	}
}

type intentCallKey struct{}

func (e ChatExecutor) ClassifyIntent(ctx context.Context, targets []accounts.ClassifierTarget, text string) map[string]string {
	// Keep the direct entry point's explicit legacy constraints, not any
	// aggregate plan or affinity key of the caller.
	classify := e.intentClassifier(ctx, text, RouteInput{
		RequestID:        RequestIDFromContext(ctx),
		RegionFilter:     regionFilterFromContext(ctx),
		AllowedProviders: append([]string(nil), allowedProvidersFrom(ctx)...),
	})
	if len(targets) == 0 || classify == nil {
		return nil
	}
	labels := make(map[string]string, len(targets))
	for _, target := range targets {
		if label := classify(target); label != "" {
			labels[target.Key()] = label
		}
	}
	return labels
}

func (e ChatExecutor) intentClassifier(ctx context.Context, text string, route RouteInput) func(accounts.ClassifierTarget) string {
	if ctx == nil {
		ctx = context.Background()
	}
	if e.Pool == nil || strings.TrimSpace(text) == "" || ctx.Value(intentCallKey{}) != nil {
		return nil
	}
	return func(target accounts.ClassifierTarget) string {
		label, err := e.oneIntent(ctx, target, text, route)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(label)
	}
}

func (e ChatExecutor) oneIntent(ctx context.Context, target accounts.ClassifierTarget, text string, route RouteInput) (string, error) {
	rawProvider := strings.ToLower(strings.TrimSpace(target.Provider))
	provider := ""
	if rawProvider != "" {
		provider = accounts.NormalizeProviderFamily(rawProvider)
	}
	// Dispatch the bare model with the classifier target's provider and any
	// explicit target region. A blank target region adds no hard pin.
	model := accounts.BareAggregationModel(rawProvider, target.Region, target.Model)
	route.PublicModel, route.RouteModel = target.Model, model
	route.ProviderFilter = provider
	if region, pin := classifierRegionPin(target.Region); pin {
		if inherited := strings.TrimSpace(route.RegionFilter); inherited != "" && accounts.NormalizeRegion(inherited) != region {
			return "", nil // Neither hard region can override the other.
		}
		route.RegionFilter = region
	}
	ctx, cancel := context.WithTimeout(WithAttemptKind(context.WithValue(ctx, intentCallKey{}, true), AttemptKindClassifier), 8*time.Second)
	defer cancel()
	result, err := e.ChatNonStreamPrepared(ctx, translate.ChatRequest{
		Model: model,
		Messages: []translate.ChatMessage{
			{Role: "system", Content: "Reply with only the path label."},
			{Role: "user", Content: text},
		},
		MaxTokens: json.RawMessage("32"),
	}, route)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(result.Content)
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = strings.TrimSpace(line[:i])
	}
	return strings.Trim(line, "\"'."), nil
}

// classifierRegionPin reports the region a classifier target explicitly
// names. A blank or auto region does not pin, so a CN-only account can still
// classify when the pipeline leaves the region empty.
func classifierRegionPin(region string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(region)) {
	case "", "auto":
		return "", false
	case "gl", "global":
		return "global", true
	default:
		return accounts.NormalizeRegion(region), true
	}
}

func latestUserText(req translate.ChatRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if strings.EqualFold(req.Messages[i].Role, "user") {
			return translate.ContentToString(req.Messages[i].Content)
		}
	}
	return ""
}

func ProviderPrefix(model string) string {
	provider, _, _ := accounts.SplitProviderModelPrefix(model)
	return provider
}

func RejectsBareModel(model string, crossProviderPool bool) bool {
	return strings.TrimSpace(model) != "" && !crossProviderPool && ProviderPrefix(model) == ""
}

// servesAggregationAlias reports whether a granted account defines this public
// alias and can actually serve its target. The model list uses the same
// account view, so an aggregation key cannot call a name it cannot see.
func (e ChatExecutor) servesAggregationAlias(model string, identity auth.Identity) bool {
	if e.Pool == nil {
		return false
	}
	want := routeModel(model)
	if want == "" || want == "auto" {
		return false
	}
	for _, item := range e.Pool.Items() {
		if !identity.AllowsProvider(item.Provider) || !identity.AllowsProviderRegion(item.Provider, item.Region) {
			continue
		}
		if !definesModelAlias(item, want) {
			continue
		}
		if itemHasModel(item, want) {
			return true
		}
	}
	return false
}

func definesModelAlias(item Item, model string) bool {
	return strings.TrimSpace(item.ModelAliases[routeModel(model)]) != ""
}

// ResolveProviderFilter parses the provider prefix (and an optional region
// qualifier) from the model id, strips both from req.Model, and returns the
// provider family and the canonical region ("" when no region was specified).
//
// Supported forms:
//   - "workbuddy/glm-5.3-flash"     → provider=workbuddy, region="" (no region pin; the pool picks)
//   - "qoder-auto/glm-5.2"          → provider=qoder, region="" (explicit auto: same as the bare prefix)
//   - "workbuddy-cn/glm-5.3-flash"  → provider=workbuddy, region=cn
//   - "workbuddy-gl/glm-5.3-flash"  → provider=workbuddy, region=global
//
// The region coexists with API-key grants: routeBaseMatches enforces both
// independently, so a prefix that conflicts with a grant yields no candidates.
func ResolveProviderFilter(req *translate.ChatRequest, crossProviderPool bool) (provider, region string) {
	provider, region, bare := accounts.SplitProviderModelPrefix(req.Model)
	if provider != "" {
		req.Model = bare
		return provider, region
	}
	if crossProviderPool || bare == "" {
		return "", ""
	}
	return "qoder", ""
}

func ApplyPinnedProviderFilter(pool *Pool, providerFilter, publicModel, prefer string) string {
	if prefer == "" || pool == nil {
		return providerFilter
	}
	if ProviderPrefix(publicModel) != "" {
		return providerFilter
	}
	item, ok := pool.ByID(prefer)
	if !ok {
		return providerFilter
	}
	pinned := accounts.NormalizeProviderFamily(item.Provider)
	if providerFilter == "" || providerFilter == pinned {
		return providerFilter
	}
	return pinned
}

func ApplyModelContextDefaults(ctx context.Context, store ModelContextStore, req *translate.ChatRequest, providerFilter string) error {
	if store == nil || req == nil || strings.TrimSpace(req.Model) == "" {
		return nil
	}
	if providerFilter != "" && providerFilter != "qoder" {
		return nil
	}
	// Qoder chat must not carry a window switch in `parameters`: the gateway
	// rejects `contextWindow`/`context_length` there with a context-length error.
	// The selected window is forwarded as `model_config.max_input_tokens`
	// instead, which the Qoder chat body already accepts (so 1M is honoured),
	// so only that field is populated here.
	contextLength, ok, err := store.GetModelContext(ctx, modelContextKey(req.Model))
	if err != nil || !ok {
		return err
	}
	value := json.RawMessage(strconv.Itoa(contextLength))
	if len(req.MaxInputTokens) == 0 {
		req.MaxInputTokens = append(json.RawMessage(nil), value...)
	}
	return nil
}

func modelContextKey(model string) string {
	return accounts.CanonicalModelID(model)
}

func NativeSessionKeyFor(req *translate.NativeResponsesRequest, identity auth.Identity) string {
	if req == nil || strings.TrimSpace(req.SessionSeed()) == "" {
		return ""
	}
	namespace := "console"
	if identity.Kind == auth.KindKey && identity.KeyID != "" {
		namespace = "key:" + identity.KeyID
	}
	sum := sha256.Sum256([]byte(namespace + "\x00native\x00" + req.SessionSeed()))
	return hex.EncodeToString(sum[:])
}

func SessionKeyFor(header string, identity auth.Identity, req translate.ChatRequest) string {
	return sessionKeyFor(header, "", identity, req)
}

// RequestedReasoningLevel surfaces the reasoning level the client asked for,
// normalized to the provider-neutral vocabulary. Empty when the request did
// not specify one.
func RequestedReasoningLevel(req translate.ChatRequest) string {
	return providers.ParseReasoningIntent(req).Level
}

// sessionAffinityDebugOn mirrors qoder2api-hub's QD_AFFINITY_DEBUG: routing
// diagnostics are opt-in so normal request paths stay quiet.
func sessionAffinityDebugOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLI2API_AFFINITY_DEBUG"))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}
