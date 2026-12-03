package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ProbeAccountResult is the outcome for one model on one account.
type ProbeAccountResult struct {
	AccountID string `json:"account_id"`
	Provider  string `json:"provider,omitempty"`
	Region    string `json:"region,omitempty"`
	OK        bool   `json:"ok"`
	Status    int    `json:"status,omitempty"`
	Code      string `json:"code,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Message   string `json:"message,omitempty"`
	LatencyMS int    `json:"latency_ms"`
}

// ProbeModelResult is the outcome for one model across every currently
// routable account. A probe never starts a request log, changes cooldowns,
// or refreshes the catalog cache.
type ProbeModelResult struct {
	Model        string               `json:"model"`
	OK           bool                 `json:"ok"`
	AccountID    string               `json:"account_id,omitempty"`
	Provider     string               `json:"provider,omitempty"`
	Status       int                  `json:"status,omitempty"`
	Code         string               `json:"code,omitempty"`
	Kind         string               `json:"kind,omitempty"`
	Message      string               `json:"message,omitempty"`
	LatencyMS    int                  `json:"latency_ms"`
	AttemptCount int                  `json:"attempt_count,omitempty"`
	Accounts     []ProbeAccountResult `json:"accounts"`
}

// probeAttempts bounds live upstream calls made by all model probes combined.
// One operator action can check many models across many accounts; without a
// shared cap a single click could open hundreds of upstream requests at once.
const maxConcurrentProbeAttempts = 8

var probeAttemptSem = make(chan struct{}, maxConcurrentProbeAttempts)

// ProbeModel checks publicModel against every currently routable account. It
// uses the pool's availability checks and caps output at one token. Each
// account is checked independently of the request router and its feedback.
func (e ChatExecutor) ProbeModel(ctx context.Context, publicModel string) ProbeModelResult {
	result := ProbeModelResult{Model: publicModel, Accounts: []ProbeAccountResult{}}
	publicModel = strings.TrimSpace(publicModel)
	if publicModel == "" {
		result.Message = "model required"
		return result
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	oneToken := json.RawMessage("1")
	request := translate.ChatRequest{
		Model:               publicModel,
		Messages:            []translate.ChatMessage{{Role: "user", Content: "hi"}},
		Stream:              false,
		MaxTokens:           oneToken,
		MaxCompletionTokens: append(json.RawMessage(nil), oneToken...),
		ReasoningEffort:     json.RawMessage(`"none"`),
		Thinking:            providers.DisabledThinkingFieldJSON(),
	}
	// Console model ids are provider-prefixed when the shared pool is off and
	// bare when it is on. Resolve prefixes while allowing both; explicit
	// region prefixes still pin the route.
	providerFilter, modelRegion := ResolveProviderFilter(&request, true)
	regionFilter := strings.TrimSpace(regionFilterFromContext(probeCtx))
	if regionFilter == "" {
		regionFilter = modelRegion
	} else if modelRegion != "" && NormalizeRegion(regionFilter) != modelRegion {
		result.Message = "no accounts available"
		return result
	}
	q := RouteQuery{
		PublicModel:      request.Model,
		ProviderFilter:   providerFilter,
		RegionFilter:     regionFilter,
		AllowedProviders: allowedProvidersFrom(probeCtx),
	}
	// Take a read-only snapshot of the matrix, excluding accounts that are
	// already cooling or busy. Each row is rechecked before dispatch.
	items := e.Pool.ReadyItems(q)
	if len(items) == 0 {
		result.Message = "no accounts available"
		return result
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Provider != items[j].Provider {
			return items[i].Provider < items[j].Provider
		}
		return items[i].ID < items[j].ID
	})

	started := time.Now()
	firstOK := -1
	for _, candidate := range items {
		accountResult, checked := e.probeAccount(probeCtx, ctx, q, candidate, request)
		if !checked {
			break
		}
		if accountResult.OK && firstOK < 0 {
			firstOK = len(result.Accounts)
		}
		result.Accounts = append(result.Accounts, accountResult)
	}

	result.AttemptCount = len(result.Accounts)
	result.LatencyMS = int(time.Since(started).Milliseconds())
	if firstOK >= 0 {
		okAccount := result.Accounts[firstOK]
		result.OK = true
		result.AccountID = okAccount.AccountID
		result.Provider = okAccount.Provider
		result.LatencyMS = okAccount.LatencyMS
		return result
	}
	if len(result.Accounts) > 0 {
		failed := result.Accounts[0]
		result.Status = failed.Status
		result.Code = failed.Code
		result.Kind = failed.Kind
		result.Message = fmt.Sprintf("all %d account checks failed; first error: %s", len(result.Accounts), failed.Message)
	}
	return result
}

// probeAccount returns false if the batch stops before checking this row.
func (e ChatExecutor) probeAccount(ctx, parentCtx context.Context, q RouteQuery, candidate Item, request translate.ChatRequest) (ProbeAccountResult, bool) {
	if ctx.Err() != nil {
		return ProbeAccountResult{}, false
	}
	// Wait for the shared probe limit before occupying an account slot.
	select {
	case probeAttemptSem <- struct{}{}:
	case <-ctx.Done():
		return ProbeAccountResult{}, false
	}
	defer func() { <-probeAttemptSem }()

	item, busy := e.Pool.reserveProbeAccount(ctx, candidate.ID, q)
	if item.ID == "" {
		if ctx.Err() != nil {
			return ProbeAccountResult{}, false
		}
		result := ProbeAccountResult{
			AccountID: candidate.ID,
			Provider:  firstNonEmpty(candidate.Provider, q.ProviderFilter),
			Region:    candidate.Region,
		}
		if busy {
			result.Code = "account_busy"
			result.Kind = accounts.KindRateLimit
			result.Message = "account is at capacity"
		} else {
			result.Status = http.StatusServiceUnavailable
			result.Code = "account_unavailable"
			result.Kind = accounts.KindUnavailable
			result.Message = "account is no longer available for this model"
		}
		return result, true
	}
	defer e.Pool.Release(item.ID)

	started := time.Now()
	accountCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if accountCtx.Err() != nil {
		return ProbeAccountResult{}, false
	}
	probeErr := e.probeModelAttempt(accountCtx, item, request)
	result := ProbeAccountResult{
		AccountID: item.ID,
		Provider:  firstNonEmpty(item.Provider, q.ProviderFilter),
		Region:    item.Region,
		LatencyMS: int(time.Since(started).Milliseconds()),
	}
	if probeErr == nil {
		result.OK = true
		result.Status = http.StatusOK
		return result, true
	}
	// A probe-owned deadline is an upstream timeout while the parent request
	// is still active. Check the deadline before the deferred cancel.
	if errors.Is(probeErr, context.DeadlineExceeded) && parentCtx.Err() == nil && errors.Is(accountCtx.Err(), context.DeadlineExceeded) {
		result.Status = http.StatusBadGateway
		result.Code = "probe_timeout"
		result.Kind = accounts.KindUnavailable
		result.Message = "upstream probe timed out"
	} else {
		classified := classifyProbeError(probeErr)
		result.Status = classified.Status
		result.Code = classified.Code
		result.Kind = classified.Kind
		result.Message = classified.Message
	}
	return result, true
}

// reserveProbeAccount rechecks a single matrix row and occupies its slot in
// the same critical section. Only that account can satisfy this reservation.
// The second result reports an otherwise eligible account at capacity.
func (p *Pool) reserveProbeAccount(ctx context.Context, id string, q RouteQuery) (Item, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ctx.Err() != nil {
		return Item{}, false
	}
	i := p.itemIndexLocked(id)
	if i < 0 {
		return Item{}, false
	}
	item := &p.items[i]
	now := time.Now()
	q, _ = p.configureRouteLocked(q, now)
	if !routeMatches(*item, q) || itemDown(*item, now) || itemModelDown(*item, q, now) {
		return Item{}, false
	}
	if itemSaturated(*item) {
		return Item{}, true
	}
	acquireItemLocked(item, now)
	return item.clone(), false
}

func (e ChatExecutor) probeModelAttempt(ctx context.Context, item Item, request translate.ChatRequest) error {
	request = sanitizeForItem(item, request)
	if isInProcessItem(item) || e.qoderDirect(item) {
		if e.Providers == nil {
			return fmt.Errorf("provider registry unavailable")
		}
		adapter, ok := e.Providers.Get(itemProvider(item))
		if !ok || adapter.Chat == nil {
			return fmt.Errorf("provider %s does not implement chat", itemProvider(item))
		}
		_, err := adapter.Chat.ChatNonStream(ctx, item.ID, request)
		return err
	}

	payload, err := json.Marshal(buildWorkerChatPayload(request, false))
	if err != nil {
		return err
	}
	httpReq, err := e.newWorkerRequest(ctx, item, payload, item.ID)
	if err != nil {
		return err
	}
	client := e.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return NewExecutionError(Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Code: "probe_request_failed", Message: err.Error(), Failover: true,
		}, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxWorkerResponseBytes))
	if resp.StatusCode >= 300 {
		classified := classifyWorkerErr(resp, string(body))
		return NewExecutionError(classified, nil)
	}
	if _, err := decodeChatResult(request, bytes.TrimSpace(body)); err != nil {
		return NewExecutionError(Classified{
			Kind: accounts.KindUnavailable, Status: http.StatusBadGateway,
			Code: "probe_decode_failed", Message: err.Error(), Failover: true,
		}, nil)
	}
	return nil
}

func classifyProbeError(err error) Classified {
	classified := ClassifyError(err)
	if classified.Kind == "" {
		classified.Kind = accounts.KindUnavailable
	}
	if classified.Status == 0 {
		classified.Status = http.StatusBadGateway
	}
	if classified.Code == "" {
		classified.Code = classified.Kind
	}
	if classified.Message == "" && err != nil {
		classified.Message = err.Error()
	}
	return classified
}
