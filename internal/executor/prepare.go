package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/core/reqtiming"
	"github.com/caigee-cmd/cli2api/internal/core/route"
	"github.com/caigee-cmd/cli2api/internal/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type PrepareError struct {
	Status  int
	Code    string
	Message string
}

// providerScope records whether the caller explicitly selected one upstream
// provider (via a provider-prefixed model or a non-pool legacy route). A
// session binding may carry the provider internally, but a bare pooled model is
// still allowed to leave a temporarily exhausted provider on failover.
type providerScopeContextKey struct{}

type providerScopeValue struct {
	scoped bool
}

func withProviderScope(ctx context.Context, scoped bool) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, providerScopeContextKey{}, providerScopeValue{scoped: scoped})
}

func providerScopeFromContext(ctx context.Context) (bool, bool) {
	if ctx == nil {
		return false, false
	}
	value, ok := ctx.Value(providerScopeContextKey{}).(providerScopeValue)
	return value.scoped, ok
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
// by the gateway. The executor never imports control directly.
// allowedGrants is the caller's API key grant list (e.g. "workbuddy:cn");
// nil/empty means no member filtering. Region-scoped entries must drop
// out-of-region members, not collapse to a family-only allow map.
type AggregationResolver interface {
	Resolve(ctx context.Context, id string, allowedGrants []string) (accounts.Aggregation, error)
}

// AggregationCatalog is implemented by the control facade. Prepare uses it to
// compile nested aggregations from the same snapshot Resolve just read.
type AggregationCatalog interface {
	Catalog(ctx context.Context) (map[string]accounts.Aggregation, error)
}

type RequestStarter interface {
	Start(entry accounts.RequestLog)
	StartDurable(ctx context.Context, entry accounts.RequestLog) error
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
	// ModelAggregation lets a key call logical model-pool IDs even when the
	// cross-provider pool setting is off.
	ModelAggregation bool
	Now              time.Time
	NewRequestID     func() string
	ModelContexts    ModelContextStore
	Catalogs         CatalogPreparer
	Aggregations     AggregationResolver
	Logs             RequestStarter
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
}

func (e ChatExecutor) Prepare(in PrepareInput) (PreparedRequest, error) {
	if in.Context == nil {
		in.Context = context.Background()
	}
	request := in.Request
	// Repair dropped/truncated tool rounds once before any provider sees the
	// history. The native raw relays also normalize their wire bodies; this
	// covers every provider that builds its own payload from ChatMessage slices.
	request.Messages = translate.NormalizeChatMessages(request.Messages)
	publicModel := request.Model
	if in.NativeRequest != nil {
		publicModel = in.NativeRequest.Model()
		request.Model = publicModel
		request.Stream = in.NativeRequest.Stream()
	}
	// Resolve a logical aggregation model into an immutable per-request plan.
	// This happens once, before any Pool lock, and the plan is carried in the
	// context so routing uses a stable snapshot (no DB/facade access under lock,
	// no cross-request mutable state). An aggregation key accepts only logical
	// models from the model pool, so the plan must exist before the key
	// contract is checked.
	var aggregatePlan *AggregatePlan
	if in.Aggregations != nil && (in.CrossProviderPool || in.ModelAggregation) &&
		(in.ModelAggregation || ProviderPrefix(publicModel) == "") {
		if plan, ok := e.resolveAggregation(in.Context, in.Aggregations, publicModel, in.Identity.AllowedProviders, request); ok {
			aggregatePlan = plan
		}
	}
	if in.ModelAggregation {
		// An aggregation key's contract is stricter than the shared pool: it may
		// only call configured logical model-pool IDs. A resolver hit is
		// authoritative even when the logical ID contains a slash.
		if aggregatePlan == nil {
			return PreparedRequest{}, &PrepareError{
				Status:  400,
				Code:    "model_not_aggregated",
				Message: "this API key only accepts its aggregated model names; call /v1/models for the list",
			}
		}
	} else if aggregatePlan == nil && RejectsBareModel(publicModel, in.CrossProviderPool) {
		return PreparedRequest{}, &PrepareError{
			Status:  400,
			Code:    "provider_prefix_required",
			Message: "cross-provider model pool is disabled; use a provider-prefixed model ID such as qoder/glm-5.2",
		}
	}

	var providerFilter, modelRegion string
	if aggregatePlan == nil {
		providerFilter, modelRegion = ResolveProviderFilter(&request, in.CrossProviderPool || in.ModelAggregation)
	}
	providerScoped := aggregatePlan == nil && (ProviderPrefix(publicModel) != "" || (!in.CrossProviderPool && providerFilter != ""))
	prefer := strings.TrimSpace(in.PreferAccount)
	baseProviderFilter := providerFilter
	providerFilter = ApplyPinnedProviderFilter(e.Pool, providerFilter, publicModel, prefer)
	if providerFilter != baseProviderFilter && !in.Identity.AllowsProvider(providerFilter) {
		// Account pinning is a routing preference, not an authorization
		// boundary. Ignore a pin that names a provider outside the key's
		// grants and continue with the caller's original provider scope; the
		// pool's grant filter still prevents touching the denied account.
		prefer = ""
		providerFilter = baseProviderFilter
	}
	if providerFilter != "" && !in.Identity.AllowsProvider(providerFilter) {
		return PreparedRequest{}, &PrepareError{
			Status:  403,
			Code:    "provider_not_allowed",
			Message: "This API key cannot use provider " + providerFilter,
		}
	}
	// Pass-through: do not invent Qoder max_input_tokens from model_settings.
	// Client MaxInputTokens (when present) still flows to the adapter.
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
	// Pass-through: aggregation reasoning_effort is catalog advertisement only.
	// Do not invent a level when the client sent none.
	var parseMs *int
	if timing := reqtiming.FromContext(in.Context); timing != nil {
		parseMs = timing.ParseMilliseconds()
	}
	if in.Logs != nil {
		start := accounts.RequestLog{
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
			ParseMs:             parseMs,
		}
		// The request ledger must contain the minimal Start row before any
		// route attempt can begin. Production recorders implement this as a
		// synchronous durable write; test/legacy recorders may fall back to
		// the non-blocking path inside StartDurable.
		if durable, ok := in.Logs.(interface {
			StartDurable(context.Context, accounts.RequestLog) error
		}); ok {
			if err := durable.StartDurable(in.Context, start); err != nil {
				return PreparedRequest{}, &PrepareError{
					Status: http.StatusServiceUnavailable, Code: "request_ledger_unavailable",
					Message: "request ledger unavailable: " + err.Error(),
				}
			}
		} else {
			in.Logs.Start(start)
		}
	}
	effectiveAllow := in.Identity.AllowedProviders
	if aggregatePlan != nil && accounts.IsAggregationOnly(in.Identity.AllowedProviders) {
		// The sentinel grant must not filter real member accounts at the pool
		// layer; membership is already constrained by the resolved plan.
		effectiveAllow = nil
	}
	ctx := WithAllowedProviders(WithRequestID(in.Context, requestID), effectiveAllow)
	ctx = withProviderScope(ctx, providerScoped)
	// Session affinity is on by default: header/conversation id when present,
	// otherwise ContentSessionSeed for multi-turn without client headers.
	// Providers read ConversationFromContext to pin Trae conversation_id and
	// Qoder session_id across turns so prefix cache stays warm.
	sessionKey := sessionKeyFor(in.SessionHeader, in.ConversationID, in.Identity, request)
	if sessionKey == "" && in.NativeRequest != nil {
		sessionKey = NativeSessionKeyFor(in.NativeRequest, in.Identity)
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
	if sessionKey != "" {
		ctx = WithSessionKey(ctx, sessionKey)
		ctx = WithConversation(ctx, sessionKey)
	}
	if modelRegion != "" {
		ctx = WithRegionFilter(ctx, modelRegion)
	}
	if requestedReasoning != "" && reasoningDebugOn() {
		log.Printf("request reasoning request_id=%q model=%q level=%q", requestID, request.Model, requestedReasoning)
	}
	if aggregatePlan != nil {
		ctx = WithAggregatePlan(ctx, aggregatePlan)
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
	if policy.ShadowInvent() {
		shadowPrepareInvent(providerFilter, request, requestedReasoning)
	}
	return PreparedRequest{
		Context:        ctx,
		RequestID:      requestID,
		Started:        started,
		Request:        request,
		NativeRequest:  in.NativeRequest,
		PublicModel:    publicModel,
		ProviderFilter: providerFilter,
		Prefer:         prefer,
	}, nil
}

// shadowPrepareInvent records prepare-time fields that older builds would invent
// from catalog/aggregation/store. Live prepare no longer fills them; this is
// observability for CLI2API_SHADOW_INVENT only.
func shadowPrepareInvent(provider string, request translate.ChatRequest, requestedReasoning string) {
	if provider == "" {
		provider = "prepare"
	}
	if len(request.MaxInputTokens) == 0 || strings.TrimSpace(string(request.MaxInputTokens)) == "null" {
		policy.LogInvent(provider, "max_input_tokens", "would_invent_model_settings", "")
	}
	if requestedReasoning == "" {
		policy.LogInvent(provider, "reasoning_effort", "would_invent_aggregation_or_catalog", "")
	}
}

// resolveAggregation attempts to resolve a bare public model ID as a logical
// aggregation model. It returns false for ordinary models so the normal route
// path is unchanged. Grants are passed through with region scope intact so
// "workbuddy:cn" cannot keep a global member in the plan; an empty allowlist
// means "all providers allowed" (nil grants).
func (e ChatExecutor) resolveAggregation(ctx context.Context, resolver AggregationResolver, model string, grants []string, request translate.ChatRequest) (*AggregatePlan, bool) {
	var allowed []string
	// An aggregation-only key must not filter members by its own sentinel
	// grant (that would drop every real provider). nil means "no member
	// filtering"; the pool-level allowlist is cleared for these requests too.
	if !accounts.IsAggregationOnly(grants) && len(grants) > 0 {
		allowed = grants
	}
	agg, err := resolver.Resolve(ctx, model, allowed)
	if err != nil || (strings.TrimSpace(agg.Document) == "" && len(agg.Members) == 0) {
		return nil, false
	}
	if strings.TrimSpace(agg.Document) != "" {
		var catalog map[string]accounts.Aggregation
		if source, ok := resolver.(AggregationCatalog); ok {
			catalog, _ = source.Catalog(ctx)
		}
		text := latestUserText(request)
		labels := map[string]string{}
		if len(text) > 0 {
			targets, err := route.ClassifierTargets(agg.ID, agg.Document, catalog)
			if err == nil {
				classifyCtx := ctx
				// Classifiers run before the request-level allowed-provider
				// context is installed. Give them the same non-aggregation
				// grants so a provider-scoped key cannot send the user's text
				// to an out-of-scope provider named in the pipeline.
				if allowed != nil {
					classifyCtx = WithAllowedProviders(ctx, grants)
				}
				labels = e.ClassifyIntent(classifyCtx, targets, text)
			}
		}
		compiled, seats, _, err := route.CompilePipeline(agg, catalog, text, labels, allowed)
		if err != nil || len(compiled.Members) == 0 {
			return nil, false
		}
		plan := NewAggregatePlan(compiled)
		plan.Seats = seats
		plan.EnableStrictSeatLock()
		return plan, true
	}
	plan := NewAggregatePlan(agg)
	plan.EnableStrictSeatLock()
	return plan, true
}

type intentCallKey struct{}

func (e ChatExecutor) ClassifyIntent(ctx context.Context, targets []accounts.ClassifierTarget, text string) map[string]string {
	if e.Pool == nil || len(targets) == 0 || strings.TrimSpace(text) == "" || ctx.Value(intentCallKey{}) != nil {
		return nil
	}
	labels := make(map[string]string, len(targets))
	for _, target := range targets {
		label, err := e.oneIntent(ctx, target, text)
		if err != nil || strings.TrimSpace(label) == "" {
			continue
		}
		labels[target.Key()] = label
	}
	return labels
}

func (e ChatExecutor) oneIntent(ctx context.Context, target accounts.ClassifierTarget, text string) (string, error) {
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, intentCallKey{}, true), 8*time.Second)
	defer cancel()
	rawProvider := strings.ToLower(strings.TrimSpace(target.Provider))
	provider := ""
	if rawProvider != "" {
		provider = accounts.NormalizeProviderFamily(rawProvider)
	}
	// ChatNonStream expects a bare model plus an explicit provider filter.
	// A prefixed classifier model makes every account look unable to serve it.
	// A blank region means any region of that provider. Only an explicit
	// region pins the pool; NormalizeRegion would turn a blank into global.
	model := accounts.BareAggregationModel(rawProvider, target.Region, target.Model)
	if region, pin := classifierRegionPin(target.Region); pin {
		ctx = WithRegionFilter(ctx, region)
	}
	result, err := e.ChatNonStream(ctx, translate.ChatRequest{
		Model: model,
		Messages: []translate.ChatMessage{
			{Role: "system", Content: "Reply with only the path label."},
			{Role: "user", Content: text},
		},
		MaxTokens: json.RawMessage("32"),
	}, "", provider)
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

// providerPrefixes are the provider segments a client may pin with a leading
// "<provider>/" model id. Command Code's own model ids are org-namespaced
// ("deepseek/…", "moonshotai/…"), so its provider prefix sits in front of an
// already-namespaced id ("command/deepseek/…"). The list is the registry's,
// not a second copy: PrefixModelEntries publishes "<id>/<model>" for every
// registered family, and a missing entry makes that id fail closed.
var (
	providerPrefixesOnce sync.Once
	providerPrefixList   []string
)

func providerPrefixes() []string {
	providerPrefixesOnce.Do(func() {
		providerPrefixList = providers.RoutePrefixes()
	})
	return providerPrefixList
}

// regionDashSuffixes are the region qualifiers that may be appended to a
// provider prefix with a dash: "workbuddy-cn/", "workbuddy-gl/",
// "workbuddy-auto/". "-auto/" is the opt-out: it pins the provider family
// while letting the pool pick the region (the lastRegion latch in pool.go).
var regionDashSuffixes = []string{"-cn/", "-gl/", "-auto/"}

// regionAliases maps shorthand region tags to canonical region IDs.
// "auto" maps to "" (no region pin), which triggers the pool's automatic
// region selection instead of a fixed region.
var regionAliases = map[string]string{
	"cn":   "cn",
	"gl":   "global",
	"auto": "",
}

// regionTag extracts the bare region tag from a dash suffix like "-cn/".
func regionTag(suffix string) string {
	return strings.TrimSuffix(strings.TrimPrefix(suffix, "-"), "/")
}

func ProviderPrefix(model string) string {
	model = strings.TrimSpace(model)
	for _, prefix := range providerPrefixes() {
		if strings.HasPrefix(model, prefix) {
			return strings.TrimSuffix(prefix, "/")
		}
		base := strings.TrimSuffix(prefix, "/")
		for _, rs := range regionDashSuffixes {
			if strings.HasPrefix(model, base+rs) {
				return base
			}
		}
	}
	return ""
}

func RejectsBareModel(model string, crossProviderPool bool) bool {
	return strings.TrimSpace(model) != "" && !crossProviderPool && ProviderPrefix(model) == ""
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
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return "", ""
	}
	for _, prefix := range providerPrefixes() {
		base := strings.TrimSuffix(prefix, "/")
		// Region-qualified dash form: "workbuddy-cn/model"
		for _, rs := range regionDashSuffixes {
			if strings.HasPrefix(model, base+rs) {
				req.Model = strings.TrimPrefix(model, base+rs)
				return accounts.NormalizeProviderFamily(base), regionAliases[regionTag(rs)]
			}
		}
		// Standard form: "workbuddy/model"
		if strings.HasPrefix(model, prefix) {
			req.Model = strings.TrimPrefix(model, prefix)
			return accounts.NormalizeProviderFamily(base), ""
		}
	}
	if crossProviderPool {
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

// ApplyModelContextDefaults is a no-op retained for the test-only api facade.
// Pass-through policy forbids inventing max_input_tokens from model_settings;
// clients must send MaxInputTokens explicitly when they want a window switch.
func ApplyModelContextDefaults(ctx context.Context, store ModelContextStore, req *translate.ChatRequest, providerFilter string) error {
	_ = ctx
	_ = store
	_ = req
	_ = providerFilter
	return nil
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

// reasoningDebugOn gates the per-request reasoning trace lines. Both the
// requested and the resolved level are already persisted in the request log and
// shown in the console, so the two stderr lines were duplicate accounting on
// every single request: opt in only while diagnosing level resolution.
func reasoningDebugOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CLI2API_REASONING_DEBUG"))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}
