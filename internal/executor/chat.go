package executor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type providerRegistry = providers.Registry

type AttemptHook func(accounts.RequestAttempt)

type ChatExecutor struct {
	Pool      *Pool
	WorkerKey string
	// WorkerKeySource, when set, supplies the live key shared by executor copies.
	WorkerKeySource func() string
	HTTPClient      *http.Client
	Providers       *providerRegistry
	OnAttempt       AttemptHook
	MaxAttempts     int
	SessionAffinity *SessionAffinity
	// OnInFlightAcquire/Release mirror Pool.Acquire/Release onto RequestRecorder
	// open-request tracking (same plane as recent_completions). Optional.
	OnInFlightAcquire func(requestID, accountID string)
	OnInFlightRelease func(requestID, accountID string)
}

type ChatResult struct {
	Model            string
	Content          string
	Reasoning        string
	ToolCalls        json.RawMessage
	FinishReason     string
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  *int
	CacheWriteTokens *int
	CachedTokens     *int
	UsageSource      string
	Credits          *float64
	ConsumedCredits  *float64
	AccountID        string
	PoolAccountID    string
	Provider         string
	AttemptCount     int
	RawNote          string
	Routing          string
	ReasoningLevel   string
	// CooldownModel is the canonical account model key, never a virtual
	// aggregate ID, per-account alias, or response model label.
	CooldownModel   string
	AggregateFEFO   bool
	InternalRetries int
}

type StreamResult struct {
	Response  *http.Response
	AccountID string
	// PoolAccountID is the pool routing key for AccountID. A worker may
	// rewrite the response account label, but session affinity and cooldown
	// bookkeeping must always address the pool item.
	PoolAccountID  string
	Provider       string
	AttemptCount   int
	TTFBMs         int
	Routing        string
	ReasoningLevel string
	// CooldownModel is the effective model key used by routing/cooldown. See
	// ChatResult.CooldownModel.
	CooldownModel   string
	AggregateFEFO   bool
	InternalRetries int
	// NativeResponses marks the body as an upstream OpenAI Responses SSE stream
	// that /v1/responses can relay verbatim instead of translating.
	NativeResponses bool
	// RequestState is the send fact of the accepted attempt that opened this
	// stream; a response head proves the request reached the upstream.
	RequestState string
	completion   *streamCompletion
}

type NativeResponseResult struct {
	Response json.RawMessage
	// CompatResult is set when a named aggregate selects a Chat member
	// for a request that also has a compatible Chat representation.
	CompatResult    *ChatResult
	AccountID       string
	PoolAccountID   string
	Provider        string
	AttemptCount    int
	Routing         string
	ReasoningLevel  string
	FinishReason    string
	PromptTokens    *int
	OutputTokens    *int
	CachedTokens    *int
	CooldownModel   string
	AggregateFEFO   bool
	InternalRetries int
}

type requestIDKey struct{}

type entryRequestIDKey struct{}

func WithRequestID(ctx context.Context, id string) context.Context {
	if strings.TrimSpace(id) == "" {
		return ctx
	}
	return context.WithValue(ctx, requestIDKey{}, id)
}

// WithEntryRequestID marks the id as allocated by the HTTP entry before auth
// and parsing. Prepare reuses this one because a rejection must be
// correlatable; a generic WithRequestID value is not trusted for that role
// (older callers may carry a stale id).
func WithEntryRequestID(ctx context.Context, id string) context.Context {
	if strings.TrimSpace(id) == "" {
		return ctx
	}
	return context.WithValue(ctx, entryRequestIDKey{}, id)
}

func EntryRequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(entryRequestIDKey{}).(string)
	return id
}

func RequestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

type allowedProvidersKey struct{}

func WithAllowedProviders(ctx context.Context, providers []string) context.Context {
	if len(providers) == 0 {
		return ctx
	}
	copied := append([]string{}, providers...)
	return context.WithValue(ctx, allowedProvidersKey{}, copied)
}

func allowedProvidersFrom(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	providers, _ := ctx.Value(allowedProvidersKey{}).([]string)
	return providers
}

type regionFilterKey struct{}

func WithRegionFilter(ctx context.Context, region string) context.Context {
	if strings.TrimSpace(region) == "" {
		return ctx
	}
	return context.WithValue(ctx, regionFilterKey{}, region)
}

func regionFilterFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	region, _ := ctx.Value(regionFilterKey{}).(string)
	return region
}

func requestContextDone(ctx context.Context, err error) bool {
	if ctx == nil || ctx.Err() == nil || err == nil {
		return false
	}
	// The caller's request has to be finished, and the error has to be that
	// context's own sentinel. errors.Is would also match an upstream that
	// wrapped context.Canceled into its own failure; that is an upstream
	// problem and must still fail over.
	return err == context.Canceled || err == context.DeadlineExceeded || errors.Is(err, ctx.Err())
}

const (
	routingPool         = "pool"
	routingPin          = "pin"
	routingSticky       = "sticky"
	routingStickyEscape = "sticky_escape"
)

// maxWorkerResponseBytes caps a fully buffered worker response. Non-stream
// completions are decoded from a single []byte; without a limit one inflated
// upstream payload could pin unbounded memory per in-flight request. 64 MiB
// matches translate.MaxCollectedResponseBytes used by the other collectors.
const maxWorkerResponseBytes = 64 << 20

type routingPlan struct {
	Source       string
	SessionKey   string
	BoundAccount string
	BoundVersion uint64
	PublicModel  string
}

func (e ChatExecutor) bindSession(plan routingPlan, accountID string) uint64 {
	if plan.Source == routingPin || plan.SessionKey == "" || e.SessionAffinity == nil {
		return 0
	}
	return e.SessionAffinity.bindVersion(plan.SessionKey, accountID)
}

func (e ChatExecutor) observeRouting(plan *routingPlan, accountID string) {
	if plan == nil || plan.Source != routingSticky || plan.BoundAccount == "" {
		return
	}
	if strings.TrimSpace(accountID) == plan.BoundAccount {
		return
	}
	plan.Source = routingStickyEscape
	if e.SessionAffinity != nil {
		e.SessionAffinity.RecordEscape(e.stickyEscapeReason(plan))
	}
}

func (e ChatExecutor) stickyEscapeReason(plan *routingPlan) string {
	if plan == nil || e.Pool == nil {
		return "upstream_failover"
	}
	item, ok := e.Pool.ByID(plan.BoundAccount)
	if !ok {
		return "account_missing"
	}
	if item.Ready != nil && !*item.Ready {
		return "not_ready"
	}
	if !item.DownUntil.IsZero() && time.Now().Before(item.DownUntil) {
		return "account_cooldown"
	}
	model := accounts.CanonicalModelID(plan.PublicModel)
	if model != "auto" {
		if until, ok := item.ModelDownUntil[model]; ok && time.Now().Before(until) {
			return "model_cooldown"
		}
	}
	if item.MaxInFlight > 0 && item.InFlight >= item.MaxInFlight {
		return "concurrency_saturated"
	}
	return "upstream_failover"
}

// CommitSession binds a successfully completed stream. The executor cannot know
// whether an SSE response reached [DONE], so the relay calls this only after it
// has finished without an upstream or client error.
func (e ChatExecutor) CommitSession(ctx context.Context, req translate.ChatRequest, routing, accountID string) {
	if routing == routingPin || e.SessionAffinity == nil {
		return
	}
	e.SessionAffinity.Bind(resolveSessionKey(ctx, req), accountID)
}

func itemProvider(item Item) string {
	return accounts.NormalizeProviderFamily(item.Provider)
}

// stickyAccountCanServeModel keeps a bound cooling empty-catalog account on
// the same model so regional escape still works, but does not let that
// unknown catalog pin a later, different model (Devin → Deepseek compact).
func stickyAccountCanServeModel(item Item, publicModel string) bool {
	if item.Models == nil && len(item.ProvenModels) > 0 {
		// A catalog is unknown, but the session has evidence for other models.
		item.Models = []string{}
	}
	// Even without positive evidence, an explicit rejection (including an
	// alias target) or a model restriction must rule out sticky preference.
	return ItemCouldServeModel(item, publicModel)
}

func NewChatExecutor(pool *Pool, workerKey string) ChatExecutor {
	if pool == nil {
		pool = NewPool(nil, nil)
	}
	return ChatExecutor{
		Pool:            pool,
		WorkerKey:       strings.TrimSpace(workerKey),
		MaxAttempts:     4,
		SessionAffinity: NewSessionAffinity(defaultSessionAffinityTTL, defaultSessionAffinityCapacity),
		HTTPClient: &http.Client{
			Timeout: 120 * time.Second,
		},
	}
}

// capacityError reports the pick result for a route whose accounts all sit
// at their concurrency cap. Cooldown and quota results are not this error:
// those stay pinned so failover does not change for a provider that is
// waiting rather than full.
func capacityError(err error) bool {
	var execution *ExecutionError
	if !errors.As(err, &execution) {
		return false
	}
	return execution.Classified.Code == "rate_limit" && execution.Classified.Message == "all accounts at capacity"
}

func (e ChatExecutor) routeQuery(prefer, providerFilter, regionFilter, publicModel string, allowed []string, excluded map[string]struct{}, eligible func(Item) bool, plan ...*AggregatePlan) RouteQuery {
	q := RouteQuery{
		PublicModel:      publicModel,
		PreferAccount:    prefer,
		ProviderFilter:   providerFilter,
		RegionFilter:     regionFilter,
		AllowedProviders: allowed,
		Excluded:         excluded,
		Eligible:         eligible,
	}
	if len(plan) > 0 && plan[0] != nil {
		p := plan[0]
		q.ModelResolver = p.resolver()
		q.StrategyOverride = string(p.Strategy)
		if p.Strategy == accounts.AggregationPriority {
			q.PriorityResolver = p.priorityResolver()
		}
		q.WeightResolver = p.weightResolver()
	}
	return q
}

// noAccountsRetryAfter mirrors runtime's workerReconcileInterval: the liveness
// watchdog re-probes an unready worker at most once per this interval, so a
// retry before then cannot observe a recovery and would just repeat the miss.
const noAccountsRetryAfter = 2 * time.Minute

// noAccountsError reports that routing found no account able to serve this
// key/model. It must be a classified error: a bare error reaches the gateway as
// an unclassified failure, which renders it as 502 "upstream_error". That reads
// as an origin outage to every client and to any proxy in front of the gateway
// (Cloudflare replaced it with its own "Bad gateway" page), while the real
// cause is local routing — no enabled account matches the key's provider grant
// or the requested model. 503 matches KindUnavailable; 429 is reserved for
// rate/credit limits in this taxonomy, and SDKs auto-retry it on a fixed
// schedule even though every such retry fails until the account is restored.
// The Retry-After hint lines up with the watchdog's per-account re-probe
// cadence, which is when a self-healing miss can actually clear.
func noAccountsError(message string) error {
	return NewExecutionError(Classified{
		Kind: accounts.KindUnavailable, Status: http.StatusServiceUnavailable,
		Code: "no_accounts", Type: "api_error", Message: message,
		Cooldown: noAccountsRetryAfter, RetryAfter: noAccountsRetryAfter, Failover: false,
	}, nil)
}

func (e ChatExecutor) logModelRouteMiss(requestID string, query RouteQuery) {
	if e.Pool == nil {
		return
	}
	allowed := append([]string(nil), query.AllowedProviders...)
	sort.Strings(allowed)
	excluded := make([]string, 0, len(query.Excluded))
	for id := range query.Excluded {
		excluded = append(excluded, id)
	}
	sort.Strings(excluded)
	summaries := make([]string, 0, e.Pool.Len())
	for _, item := range e.Pool.Items() {
		summaries = append(summaries, modelRouteAccountSummary(item, query.PublicModel, query.Excluded))
	}
	log.Printf("model route unavailable request_id=%q model=%q provider=%q region=%q prefer=%q allowed=%q excluded=%q accounts=[%s]",
		requestID, query.PublicModel, query.ProviderFilter, query.RegionFilter, query.PreferAccount,
		strings.Join(allowed, ","), strings.Join(excluded, ","), strings.Join(summaries, " "))
}

func modelRouteAccountSummary(item Item, publicModel string, excluded map[string]struct{}) string {
	ready := item.Ready == nil || *item.Ready
	hot := item.Hot != nil && *item.Hot
	quotaExceeded := item.Quota != nil && item.Quota.Exceeded
	_, isExcluded := excluded[item.ID]
	want := accounts.CanonicalModelID(publicModel)
	catalogHas, provenHas := false, false
	for _, model := range item.Models {
		catalogHas = catalogHas || accounts.CanonicalModelID(model) == want
	}
	for _, model := range item.ProvenModels {
		provenHas = provenHas || accounts.CanonicalModelID(model) == want
	}
	catalog := "unknown"
	if item.Models != nil {
		catalog = fmt.Sprintf("count:%d models:%s", len(item.Models), compactModelList(item.Models, 12))
	}
	catalogAge := "unknown"
	if !item.ModelsAt.IsZero() {
		catalogAge = time.Since(item.ModelsAt).Round(time.Second).String()
	}
	modelDownUntil := time.Time{}
	if item.ModelDownUntil != nil {
		modelDownUntil = item.ModelDownUntil[want]
	}
	return fmt.Sprintf("{id:%q provider:%q region:%q ready:%t hot:%t quota_exceeded:%t down_until:%q model_down_until:%q in_flight:%d/%d excluded:%t catalog_has:%t proven_has:%t catalog_age:%q catalog:%q}",
		item.ID, item.Provider, item.Region, ready, hot, quotaExceeded, logTime(item.DownUntil), logTime(modelDownUntil),
		item.InFlight, item.MaxInFlight, isExcluded, catalogHas, provenHas, catalogAge, catalog)
}

func compactModelList(models []string, limit int) string {
	if len(models) == 0 {
		return "[]"
	}
	if limit <= 0 || limit > len(models) {
		limit = len(models)
	}
	shown := append([]string(nil), models[:limit]...)
	if limit < len(models) {
		return fmt.Sprintf("[%s,+%d]", strings.Join(shown, ","), len(models)-limit)
	}
	return "[" + strings.Join(shown, ",") + "]"
}

func logTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

func quotaBlockedMessage(publicModel string) string {
	if strings.TrimSpace(publicModel) != "" {
		return fmt.Sprintf("all accounts that can serve %s are out of quota", publicModel)
	}
	return "all accounts are out of quota"
}

func coolingPickError(item Item, publicModel, modelKey string, retryAfter time.Duration) error {
	failover := true
	kind := accounts.KindRateLimit
	code := "rate_limit"
	typ := "api_error"
	message := "all accounts are cooling down"
	if !item.DownUntil.IsZero() && time.Now().Before(item.DownUntil) && item.LastKind == accounts.KindQuota {
		kind = accounts.KindQuota
		code = "insufficient_quota"
		typ = "insufficient_quota"
		// The pool is already out of accounts, so this response is terminal
		// even though a single account's quota error would fail over.
		if strings.TrimSpace(publicModel) != "" {
			message = fmt.Sprintf("all accounts that can serve %s are on quota cooldown", publicModel)
		} else {
			message = "all accounts are on quota cooldown"
		}
	} else if strings.TrimSpace(publicModel) != "" {
		if until, ok := item.ModelDownUntil[modelKey]; ok && !until.IsZero() {
			message = fmt.Sprintf("model %s is cooling down on all available accounts", publicModel)
		}
	}
	return NewExecutionError(Classified{
		Kind: kind, Status: 429, Code: code, Type: typ, Message: message,
		Cooldown: retryAfter, RetryAfter: retryAfter, Failover: failover,
	}, nil)
}

func (e ChatExecutor) attemptsFor(providerFilter, regionFilter, publicModel string, allowed []string, predicate func(Item) bool, resolver ...func(Item) string) int {
	var resolve func(Item) string
	if len(resolver) > 0 {
		resolve = resolver[0]
	}
	maxAttempts := e.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 4
	}
	if maxAttempts > 64 {
		maxAttempts = 64
	}
	if e.Pool != nil {
		query := e.routeQuery("", providerFilter, regionFilter, publicModel, allowed, nil, predicate)
		query.ModelResolver = resolve
		if n := e.Pool.LenRoute(query); n > 0 {
			if n > maxAttempts {
				return maxAttempts
			}
			return n
		}
	}
	return 1
}

// keyGrantedSingleRegion inspects an API key allowlist for one provider
// family. It returns the single region the grants narrow the family to, with
// narrowed=true. A bare family entry or an empty allowlist means every region
// (narrowed=false); two or more distinct region grants also stay false — in
// that case region stickiness keeps working exactly as before: the first
// picked account decides the region for the rest of the request.
func keyGrantedSingleRegion(providerFilter string, allowed []string) (string, bool) {
	if providerFilter == "" || len(allowed) == 0 {
		return "", false
	}
	regions, allRegions := accounts.GrantedRegions(providerFilter, allowed)
	if allRegions || len(regions) != 1 {
		return "", false
	}
	return regions[0], true
}

// qoderDirect reports whether this Qoder account chats through the registered
// adapter instead of its login worker. Tests that stub a worker URL and do not
// register the adapter stay on the worker path.
func (e ChatExecutor) qoderDirect(item Item) bool {
	if itemProvider(item) != "qoder" || e.Providers == nil {
		return false
	}
	adapter, ok := e.Providers.Get("qoder")
	return ok && adapter.Chat != nil
}

func isInProcessItem(item Item) bool {
	if item.Runtime == string(providers.RuntimeInProcess) {
		return true
	}
	if itemProvider(item) != "qoder" && item.URL == "" {
		return true
	}
	return false
}

// ObserveStreamFailure applies a post-headers streaming failure to the pool.
// Upstream can answer 200 and then fail inside the SSE body, which happens
// after the executor already returned a successful StreamResult; the relay
// error is the first place the failure is observable. Same-account retry is
// impossible at that point (bytes are on the wire), so this only records the
// classified state for the next request's scheduling.
func (e ChatExecutor) ObserveStreamFailure(accountID string, err error, model string) {
	if e.Pool == nil || accountID == "" || err == nil || requestContextDone(nil, err) {
		return
	}
	classified := ClassifyError(err)
	if classified.Kind == "" || classified.Kind == accounts.KindCanceled {
		return
	}
	if classified.Kind == accounts.KindInvalidRequest {
		// The request body was rejected; the account itself is healthy.
		return
	}
	if classified.Kind == accounts.KindModelNotAvailable {
		e.handleModelAvailabilityFailure("", "stream_body", accountID, model, classified)
		return
	}
	if classified.Kind == accounts.KindQuota && classified.Cooldown <= 0 {
		// The response already went out with 200, so there is no other account
		// to fail over to. Still cool this one down, or the next request picks
		// it again and fails the same way.
		classified.Cooldown = NextLocalMidnightCooldown()
	}
	e.markClassified(accountID, classified, model)
}

// errEmptyStream means the upstream answered 200 and then closed the body
// before sending a single SSE line. Historically quota-exhausted accounts did
// this and the executor recorded it as a success.
var errEmptyStream = errors.New("upstream answered 200 but the stream was empty before the first event")

// replayReadCloser replays the bytes consumed by the probe and then continues
// reading from the live upstream body.
type replayReadCloser struct {
	io.Reader
	io.Closer
}

// probeStreamBody examines the first complete SSE event before anything is
// exposed. SSE can span multiple data lines; deciding on the first line can
// turn a retryable error into an already-committed stream.
func probeStreamBody(body io.ReadCloser) (io.ReadCloser, Classified, error) {
	if body == nil {
		return nil, Classify(0, errEmptyStream.Error(), "", accounts.KindUnavailable, ""), errEmptyStream
	}
	reader := bufio.NewReaderSize(body, 64*1024)
	var consumed bytes.Buffer
	var fieldData []string
	var eventName string
	var lineStart int
	replay := func() io.ReadCloser {
		return &replayReadCloser{Reader: io.MultiReader(&consumed, reader), Closer: body}
	}
	for {
		part, err := reader.ReadSlice('\n')
		if consumed.Len()+len(part) > maxWorkerResponseBytes {
			body.Close()
			err := fmt.Errorf("upstream stream exceeded %d bytes before its first event", maxWorkerResponseBytes)
			return nil, Classify(0, err.Error(), "", accounts.KindUnavailable, ""), err
		}
		consumed.Write(part)
		if err == bufio.ErrBufferFull {
			continue
		}
		line := strings.TrimRight(string(consumed.Bytes()[lineStart:]), "\r\n")
		lineStart = consumed.Len()
		blank := strings.TrimSpace(line) == ""
		field, value, _ := strings.Cut(line, ":")
		switch {
		case blank || field == "" || field == "id" || field == "retry":
		case field == "event":
			eventName = strings.TrimSpace(value)
		case field == "data":
			fieldData = append(fieldData, strings.TrimPrefix(value, " "))
		default:
			// Compatibility: leave non-SSE responses to the relay.
			return replay(), Classified{}, nil
		}
		if blank || err != nil {
			data := strings.Join(fieldData, "\n")
			if failure := ClassifyStreamEvent(eventName, data); failure != nil {
				body.Close()
				classified := ClassifyError(failure)
				return nil, classified, fmt.Errorf("upstream stream failed before the first event: %w", failure)
			}
			if strings.TrimSpace(data) != "" {
				return replay(), Classified{}, nil
			}
			eventName = ""
			fieldData = fieldData[:0]
		}
		if err == nil {
			continue
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			// Preserve the relay contract: context sentinels in an accepted
			// response body surface as stream cancellation, not account health.
			return replay(), Classified{}, nil
		}
		body.Close()
		if errors.Is(err, io.EOF) {
			return nil, Classify(0, errEmptyStream.Error(), "", accounts.KindUnavailable, ""), errEmptyStream
		}
		return nil, Classify(0, err.Error(), "", accounts.KindUnavailable, ""), err
	}
}

func (e ChatExecutor) handleModelAvailabilityFailure(requestID, source, accountID, model string, classified Classified) {
	if e.Pool == nil || accountID == "" {
		return
	}
	item, _ := e.Pool.ByID(accountID)
	action := "preserve_catalog"
	if shouldEvictUnavailableModel(classified) {
		e.Pool.RemoveModel(accountID, model)
		action = "evict_model"
	}
	log.Printf("model route account failure request_id=%q source=%q account=%q provider=%q region=%q model=%q kind=%q code=%q status=%d action=%q message=%q account_state=%s",
		requestID, source, accountID, item.Provider, item.Region, model, classified.Kind, classified.Code,
		classified.Status, action, truncateLogValue(classified.Message, 300), modelRouteAccountSummary(item, model, nil))
}

func shouldEvictUnavailableModel(classified Classified) bool {
	if classified.Kind != accounts.KindModelNotAvailable {
		return false
	}
	searchable := strings.ToLower(strings.Join([]string{classified.Code, classified.Message}, " "))
	return !strings.Contains(searchable, "model_catalog_unavailable") &&
		!strings.Contains(searchable, "dynamic model catalog is unavailable") &&
		!strings.Contains(searchable, "model catalog unavailable")
}

func truncateLogValue(value string, limit int) string {
	value = strings.TrimSpace(value)
	if limit <= 0 || len(value) <= limit {
		return value
	}
	return value[:limit] + "..."
}

// markClassified records a classified failure. model scopes the cooldown to
// the requested public model so one rate-limited model does not take the
// whole account offline; pass "" for an account-wide cooldown.
func (e ChatExecutor) markClassified(id string, c Classified, model string) {
	if e.Pool == nil || id == "" {
		return
	}
	if c.Model == "" && c.Kind == accounts.KindRateLimit {
		c.Model = e.cooldownModel(id, model)
	}
	e.Pool.MarkClassified(id, c)
}

// cooldownModel records the account's real catalog model when the client
// used that account's alias, so the alias and the real name share one cooldown.
func (e ChatExecutor) cooldownModel(id, model string) string {
	if e.Pool == nil || id == "" {
		return model
	}
	item, ok := e.Pool.ByID(id)
	if !ok {
		return model
	}
	return AccountModelID(item, model)
}

type attemptKindKey struct{}

const (
	AttemptKindRoute      = "route"
	AttemptKindClassifier = "classifier"
)

// WithAttemptKind marks a nested dispatch (the aggregation intent classifier)
// so its attempt row is distinguishable from the main routed attempt.
func WithAttemptKind(ctx context.Context, kind string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, attemptKindKey{}, kind)
}

func attemptKindFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	kind, _ := ctx.Value(attemptKindKey{}).(string)
	return kind
}

func (e ChatExecutor) recordAttempt(ctx context.Context, attempt accounts.RequestAttempt) {
	if e.OnAttempt == nil {
		return
	}
	if attempt.ID == "" {
		attempt.ID = accounts.NewAttemptID()
	}
	if attempt.RequestID == "" {
		attempt.RequestID = RequestIDFromContext(ctx)
	}
	if attempt.RequestID == "" {
		return
	}
	if attempt.AttemptKind == "" {
		attempt.AttemptKind = attemptKindFromContext(ctx)
	}
	if attempt.AttemptKind == "" {
		attempt.AttemptKind = AttemptKindRoute
	}
	e.OnAttempt(attempt)
}

// buildWorkerChatPayload is the OpenAI-shaped body a non-Qoder worker stub
// still accepts. Qoder production chat does not use it.
func buildWorkerChatPayload(req translate.ChatRequest, stream bool) map[string]any {
	payload := map[string]any{
		"model":    req.Model,
		"messages": req.Messages,
		"stream":   stream,
	}
	if len(req.MaxCompletionTokens) > 0 {
		payload["max_tokens"] = json.RawMessage(req.MaxCompletionTokens)
	} else if len(req.MaxTokens) > 0 {
		payload["max_tokens"] = json.RawMessage(req.MaxTokens)
	}
	if len(req.Temperature) > 0 {
		payload["temperature"] = json.RawMessage(req.Temperature)
	}
	if len(req.Tools) > 0 {
		payload["tools"] = json.RawMessage(req.Tools)
	}
	if len(req.ToolChoice) > 0 {
		payload["tool_choice"] = json.RawMessage(req.ToolChoice)
	}
	if len(req.ReasoningEffort) > 0 {
		payload["reasoning_effort"] = json.RawMessage(req.ReasoningEffort)
	}
	return payload
}

func (e ChatExecutor) newWorkerRequest(ctx context.Context, item Item, payload []byte, prefer string) (*http.Request, error) {
	account := prefer
	if account == "" {
		account = item.ID
	}
	key := e.WorkerKey
	if e.WorkerKeySource != nil {
		key = e.WorkerKeySource()
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(item.URL, "/")+"/v1/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if key != "" {
		httpReq.Header.Set("Authorization", "Bearer "+key)
	}
	if account != "" {
		httpReq.Header.Set("X-Qoder-Account", account)
	}
	if requestID := RequestIDFromContext(ctx); requestID != "" {
		httpReq.Header.Set("X-Request-Id", requestID)
	}
	return httpReq, nil
}

func classifyWorkerErr(resp *http.Response, body string) Classified {
	status := 0
	retryAfter := ""
	kind := ""
	failover := ""
	if resp != nil {
		status = resp.StatusCode
		retryAfter = resp.Header.Get("Retry-After")
		kind = resp.Header.Get("X-Qoder-Error-Kind")
		failover = resp.Header.Get("X-Qoder-Failover")
	}
	return Classify(status, body, retryAfter, kind, failover)
}

func (e ChatExecutor) releaseInFlight(requestID, id string) {
	if e.Pool != nil {
		e.Pool.Release(id)
	}
	if e.OnInFlightRelease != nil && requestID != "" {
		e.OnInFlightRelease(requestID, id)
	}
}

// sanitizeForItem also resolves the native spelling for explicit probes.
func sanitizeForItem(item Item, req translate.ChatRequest) translate.ChatRequest {
	return targetFor(item, req.Model).request(req)
}

func sanitizeChatForItem(item Item, req translate.ChatRequest) translate.ChatRequest {
	if item.DropSystemPrompt && itemProvider(item) != "qoder" {
		req = translate.DropSystemMessages(req)
	}
	return req
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstIntPtr(vals ...*int) *int {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func decodeChatResult(req translate.ChatRequest, body []byte) (ChatResult, error) {
	var parsed struct {
		Model string `json:"model"`
		Usage struct {
			PromptTokens             int      `json:"prompt_tokens"`
			CompletionTokens         int      `json:"completion_tokens"`
			CacheReadTokens          *int     `json:"cache_read_tokens"`
			CacheReadInputTokens     *int     `json:"cache_read_input_tokens"`
			CachedTokens             *int     `json:"cached_tokens"`
			CachedContentTokenCount  *int     `json:"cached_content_token_count"`
			CacheWriteTokens         *int     `json:"cache_write_tokens"`
			CacheCreationInputTokens *int     `json:"cache_creation_input_tokens"`
			PromptCacheHitTokens     *int     `json:"prompt_cache_hit_tokens"`
			Source                   string   `json:"source"`
			Credits                  *float64 `json:"credits"`
			PromptDetails            struct {
				CachedTokens *int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
			InputDetails struct {
				CachedTokens     *int `json:"cached_tokens"`
				CacheWriteTokens *int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string          `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return ChatResult{}, fmt.Errorf("decode worker response: %w; body=%s", err, truncateErr(string(body)))
	}
	content := ""
	reasoning := ""
	var toolCalls json.RawMessage
	finishReason := "stop"
	if len(parsed.Choices) > 0 {
		content = parsed.Choices[0].Message.Content
		reasoning = parsed.Choices[0].Message.ReasoningContent
		toolCalls = parsed.Choices[0].Message.ToolCalls
		if parsed.Choices[0].FinishReason != "" {
			finishReason = parsed.Choices[0].FinishReason
		} else if len(toolCalls) > 0 && string(toolCalls) != "null" {
			finishReason = "tool_calls"
		}
	}
	model := parsed.Model
	if model == "" {
		model = req.Model
	}
	source := parsed.Usage.Source
	if source == "" {
		source = "estimate"
	}
	cacheRead := firstIntPtr(
		parsed.Usage.CacheReadTokens,
		parsed.Usage.CacheReadInputTokens,
		parsed.Usage.PromptDetails.CachedTokens,
		parsed.Usage.InputDetails.CachedTokens,
		parsed.Usage.PromptCacheHitTokens,
		parsed.Usage.CachedTokens,
		parsed.Usage.CachedContentTokenCount,
	)
	cacheWrite := firstIntPtr(
		parsed.Usage.CacheWriteTokens,
		parsed.Usage.CacheCreationInputTokens,
		parsed.Usage.InputDetails.CacheWriteTokens,
	)
	cachedTokens := firstIntPtr(parsed.Usage.PromptDetails.CachedTokens, parsed.Usage.InputDetails.CachedTokens, cacheRead)
	return ChatResult{
		Model:            model,
		Content:          content,
		Reasoning:        reasoning,
		ToolCalls:        toolCalls,
		FinishReason:     finishReason,
		PromptTokens:     parsed.Usage.PromptTokens,
		CompletionTokens: parsed.Usage.CompletionTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		CachedTokens:     cachedTokens,
		UsageSource:      source,
		Credits:          parsed.Usage.Credits,
	}, nil
}

func (e ChatExecutor) streamHTTPClient() *http.Client {
	client := e.HTTPClient
	if client == nil {
		return http.DefaultClient
	}
	if client.Timeout > 0 {
		streamClient := *client
		streamClient.Timeout = 0
		return &streamClient
	}
	return client
}

func ptrInt(value int) *int { return &value }

func ptrTime(value time.Time) *time.Time { return &value }

func truncateErr(msg string) string {
	msg = strings.TrimSpace(msg)
	if len(msg) <= 500 {
		return msg
	}
	return msg[:500]
}

// logResolvedReasoning emits one line per successful chat attempt showing the
// reasoning level actually sent upstream. Empty levels are omitted to keep
// noise down for providers that do not accept a reasoning knob.
func logResolvedReasoning(ctx context.Context, source string, item Item, model, level string) {
	if level == "" {
		return
	}
	log.Printf("chat reasoning resolved request_id=%q source=%q account=%q provider=%q model=%q level=%q",
		RequestIDFromContext(ctx), source, item.ID, item.Provider, model, level)
}
