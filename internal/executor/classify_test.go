package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestClassifyIntentResolvesProviderPrefix(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Runtime: "in_process", Models: []string{"glm-5.2"}})
	registry := providers.NewRegistry()
	fake := &fakeInProcessChat{}
	registry.Register(providers.Adapter{ID: "qoder", Chat: fake})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	target := accounts.ClassifierTarget{Provider: "qoder", Region: "global", Model: "qoder/glm-5.2"}
	got := ex.ClassifyIntent(context.Background(), []accounts.ClassifierTarget{target}, "hello")
	if got[target.Key()] != "OK" || fake.calls != 1 {
		t.Fatalf("labels=%v calls=%d", got, fake.calls)
	}
}

func TestClassifyIntentBlankRegionCanUseAnyRegion(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "cn", Runtime: "in_process", Models: []string{"glm-5.2"}})
	registry := providers.NewRegistry()
	fake := &fakeInProcessChat{}
	registry.Register(providers.Adapter{ID: "qoder", Chat: fake})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	target := accounts.ClassifierTarget{Provider: "qoder", Model: "glm-5.2"}
	got := ex.ClassifyIntent(context.Background(), []accounts.ClassifierTarget{target}, "hello")
	if got[target.Key()] != "OK" || fake.calls != 1 {
		t.Fatalf("blank region should reach a cn account, labels=%v calls=%d", got, fake.calls)
	}
}

func TestClassifyIntentExplicitGlobalSkipsOtherRegions(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "cn", Runtime: "in_process", Models: []string{"glm-5.2"}})
	registry := providers.NewRegistry()
	fake := &fakeInProcessChat{}
	registry.Register(providers.Adapter{ID: "qoder", Chat: fake})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	target := accounts.ClassifierTarget{Provider: "qoder", Region: "global", Model: "glm-5.2"}
	got := ex.ClassifyIntent(context.Background(), []accounts.ClassifierTarget{target}, "hello")
	if len(got) != 0 || fake.calls != 0 {
		t.Fatalf("explicit global used a cn account, labels=%v calls=%d", got, fake.calls)
	}
}

func TestClassifyIntentHonorsAllowedProviders(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "q1", Provider: "qoder", Region: "global", Runtime: "in_process", Models: []string{"glm-5.2"}})
	registry := providers.NewRegistry()
	fake := &fakeInProcessChat{}
	registry.Register(providers.Adapter{ID: "qoder", Chat: fake})
	ex := NewChatExecutor(pool, "")
	ex.Providers = registry
	target := accounts.ClassifierTarget{Provider: "qoder", Region: "global", Model: "glm-5.2"}

	got := ex.ClassifyIntent(WithAllowedProviders(context.Background(), []string{"workbuddy"}), []accounts.ClassifierTarget{target}, "hello")
	if len(got) != 0 || fake.calls != 0 {
		t.Fatalf("out-of-grant classifier labels=%v calls=%d", got, fake.calls)
	}

	got = ex.ClassifyIntent(WithAllowedProviders(context.Background(), []string{"qoder"}), []accounts.ClassifierTarget{target}, "hello")
	if got[target.Key()] != "OK" || fake.calls != 1 {
		t.Fatalf("granted classifier labels=%v calls=%d", got, fake.calls)
	}
}

func TestClassifyPromptLimitDoesNotCoolAccount(t *testing.T) {
	got := Classify(500, `{"error":{"code":"insufficient_quota","message":"token-limit"}}`, "", "", "")
	if got.Kind != KindInvalidRequest || got.Failover || got.Status != 400 || got.Cooldown != 0 {
		t.Fatalf("got %#v", got)
	}
}

func TestNextLocalMidnightCooldown(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, time.September, 4, 23, 45, 0, 0, loc)
	if got := NextLocalMidnightCooldownAt(now); got != 15*time.Minute {
		t.Fatalf("cooldown=%s", got)
	}

	utc := time.Date(2026, time.September, 4, 23, 45, 0, 0, time.UTC)
	if got := NextLocalMidnightCooldownAt(utc); got != 15*time.Minute {
		t.Fatalf("utc cooldown=%s", got)
	}
}

func TestClassifyHardQuotaFailovers(t *testing.T) {
	got := Classify(429, `{"error":{"code":"insufficient_quota","message":"account quota exhausted"}}`, "", "", "")
	if got.Kind != KindQuota || !got.Failover || got.Status != 429 || got.Cooldown <= 0 || got.Cooldown > 24*time.Hour {
		t.Fatalf("got %#v", got)
	}
}

func TestClassifyCodeBuddyQuotaExhausted(t *testing.T) {
	got := Classify(400, `{"error":{"data":{"code":14018,"msg":"额度已用尽，请购买加量包"}}}`, "", "", "")
	if got.Kind != KindQuota || !got.Failover || got.Status != 429 || got.Cooldown <= 0 || got.Cooldown > 24*time.Hour {
		t.Fatalf("got %+v", got)
	}
}

func TestClassifyRateLimitHonorsRetryAfter(t *testing.T) {
	got := Classify(429, "too many requests", "90", "", "")
	if got.Kind != KindRateLimit || !got.Failover || !got.Hard || got.Cooldown != 90*time.Second {
		t.Fatalf("got %+v", got)
	}
	plain := Classify(429, "too many requests", "", "", "")
	if plain.Hard {
		t.Fatalf("unhinted 429 must keep soft-open behavior: %+v", plain)
	}
}

func TestClassifyResponsesFailedEventUsesNestedError(t *testing.T) {
	body := `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"rate_limit_exceeded","message":"slow down"}}}`
	got := Classify(0, body, "", "", "")
	if got.Kind != KindRateLimit || got.Status != http.StatusTooManyRequests || got.Code != "rate_limit_exceeded" || !got.Failover {
		t.Fatalf("rate-limited response.failed = %+v", got)
	}

	invalid := Classify(0, `{"type":"response.failed","response":{"error":{"code":"invalid_request_error","message":"bad input"}}}`, "", "", "")
	if invalid.Kind != KindInvalidRequest || invalid.Status != http.StatusBadRequest || invalid.Failover {
		t.Fatalf("invalid response.failed = %+v", invalid)
	}

	classified := ClassifyError(&translate.ResponsesStreamFailure{Body: body})
	if classified.Kind != KindRateLimit || classified.Code != "rate_limit_exceeded" || classified.Status != http.StatusTooManyRequests {
		t.Fatalf("typed ResponsesStreamFailure = %+v", classified)
	}
}

func TestClassifyErrorResponsesIncompleteDoesNotCoolAccount(t *testing.T) {
	got := ClassifyError(translate.ErrResponsesIncomplete)
	if got.Kind != KindUnavailable || got.Code != "upstream_stream_incomplete" || got.Status != http.StatusBadGateway || !got.Failover || got.Cooldown != 0 {
		t.Fatalf("Responses incomplete classified = %+v", got)
	}
}

func TestClassifyErrorDoesNotCoolKiroServerToolRejection(t *testing.T) {
	got := ClassifyError(&providers.Error{
		Kind:    KindInvalidRequest,
		Status:  400,
		Code:    "invalid_request",
		Type:    "invalid_request_error",
		Message: "kiro does not support Anthropic server tools: computer_20250124",
	})
	if got.Kind != KindInvalidRequest || got.Failover || got.Cooldown != 0 || got.Status != 400 {
		t.Fatalf("server tool rejection must stay on the request, got %+v", got)
	}
}

func TestClassifyErrorClampsProviderRateLimitCooldown(t *testing.T) {
	got := ClassifyError(&providers.Error{
		Kind: KindRateLimit, Status: 429, Message: "slow down", RetryAfter: 5 * time.Second,
	})
	if got.Kind != KindRateLimit || got.Cooldown != 30*time.Second || got.RetryAfter != 30*time.Second {
		t.Fatalf("got %+v", got)
	}
}

func TestClassifyErrorMarksExplicitRateLimitAsHard(t *testing.T) {
	got := ClassifyError(&providers.Error{
		Kind: KindRateLimit, Status: 429, Message: "reset at 2026-12-22 12:09:56 UTC+8",
		RetryAfter: 7 * time.Minute,
	})
	if got.Kind != KindRateLimit || !got.Hard || got.Cooldown != 7*time.Minute {
		t.Fatalf("explicit rate reset = %+v", got)
	}
	queued := ClassifyError(&providers.Error{
		Kind: KindRateLimit, Status: 429, Code: providers.CodeUpstreamQueued,
		Message: "queued", RetryAfter: time.Minute,
	})
	if queued.Hard {
		t.Fatalf("queued response is not a hard model failure: %+v", queued)
	}
}

func TestClassifyErrorUsesTraeHardRateCode(t *testing.T) {
	got := ClassifyError(&providers.Error{
		Kind: KindRateLimit, Status: 429, Message: "hard rate limit", Code: "4011",
	})
	if got.Kind != KindRateLimit || !got.Failover || !got.Hard || got.Cooldown != 5*time.Minute {
		t.Fatalf("4011 hard cooldown must be executor-owned, got %+v", got)
	}
}

func TestClassifyErrorKeepsJSONRetryAfterWhenCodeIsSet(t *testing.T) {
	got := ClassifyError(&providers.Error{
		Kind: KindRateLimit, Status: 429, Code: "429",
		Message: `{"code":429,"message":"slow down","retry_after":120}`,
	})
	if got.Kind != KindRateLimit || got.Cooldown != 120*time.Second || got.RetryAfter != 120*time.Second {
		t.Fatalf("retry_after JSON must survive a separate code field, got %+v", got)
	}
}

func TestClassifyErrorHonorsProviderQuotaReset(t *testing.T) {
	got := ClassifyError(&providers.Error{
		Kind: KindQuota, Status: 429, Message: "usage quota exhausted", RetryAfter: 13 * time.Minute,
	})
	if got.Kind != KindQuota || !got.Failover || got.Cooldown != 13*time.Minute || got.RetryAfter != 13*time.Minute {
		t.Fatalf("quota reset hint must replace local midnight and still fail over, got %+v", got)
	}
	if got.Model != "" {
		t.Fatalf("quota cooldown must stay account-wide, got model %q", got.Model)
	}
}

func TestClassifyErrorIgnoresProviderFailoverAndAuthCooldown(t *testing.T) {
	got := ClassifyError(&providers.Error{
		Kind: KindQuota, Status: 429, Message: "plan exhausted",
	})
	if got.Kind != KindQuota || !got.Failover || got.Cooldown <= 0 || got.Cooldown > 24*time.Hour {
		t.Fatalf("quota without a reset hint must use local midnight, got %+v", got)
	}

	got = ClassifyError(&providers.Error{
		Kind: KindAuth, Status: 401, Message: "session dead", RetryAfter: 30 * time.Minute,
	})
	if got.Kind != KindAuth || !got.Failover || got.Cooldown != 30*time.Second {
		t.Fatalf("auth cooldown/failover must be executor-owned, got %+v", got)
	}
}

func TestClassifyAuth(t *testing.T) {
	got := Classify(403, "unauthorized credential", "", "", "")
	if got.Kind != KindAuth || !got.Failover || got.Status != 403 {
		t.Fatalf("got %+v", got)
	}
}

func TestClassifyDoesNotTreatDigitSubstringAsAuth(t *testing.T) {
	got := Classify(500, "upstream fail ref=req401abc", "", "", "")
	if got.Kind == KindAuth {
		t.Fatalf("req401abc must not classify as auth: %+v", got)
	}
	got = Classify(502, "gateway timeout id=x403y", "", "", "")
	if got.Kind == KindAuth {
		t.Fatalf("x403y must not classify as auth: %+v", got)
	}
	got = Classify(500, "http status 401 from token endpoint", "", "", "")
	if got.Kind != KindAuth {
		t.Fatalf("tokenized 401 must remain auth: %+v", got)
	}
}

func TestClassifyFailoverHintOverrides(t *testing.T) {
	got := Classify(429, "too many requests", "10", KindRateLimit, "0")
	if got.Failover {
		t.Fatalf("hint 0 should disable failover: %+v", got)
	}
}

func TestClassifyModelNotAvailableDoesNotCooldown(t *testing.T) {
	got := Classify(400, `{"error":{"message":"model_not_available: hy3 is not available for this Qoder account","code":"model_not_available"}}`, "", "", "")
	if got.Kind != KindModelNotAvailable || !got.Failover || got.Cooldown != 0 || got.Status != 400 {
		t.Fatalf("got %+v", got)
	}
}

func TestClassifyWorkBuddyModelUnavailableOverridesInvalidRequestHint(t *testing.T) {
	body := `{"code":11102,"msg":"model [DeepSeek-V4.1-Flash] service info not found","displayMsg":{"en":"Model unavailable. Please switch models"}}`
	got := Classify(400, body, "", KindInvalidRequest, "")
	if got.Kind != KindModelNotAvailable || !got.Failover || got.Cooldown != 0 || got.Status != 400 {
		t.Fatalf("got %#v", got)
	}
	if got.Code != "11102" || !strings.Contains(got.Message, "service info not found") {
		t.Fatalf("upstream identity lost: %#v", got)
	}
}

func TestClassifyProductionErrorTaxonomyMatrix(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		kindHint   string
		wantKind   string
		wantFail   bool
		wantStatus int
	}{
		{
			name: "workbuddy model missing", status: 400, kindHint: KindInvalidRequest,
			body:     `{"code":11102,"msg":"model [DeepSeek-V4.1-Flash] service info not found"}`,
			wantKind: KindModelNotAvailable, wantFail: true, wantStatus: 400,
		},
		{
			name: "trae solo quota string", status: 400,
			body:     `solo error code=4008 msg=Your requests have exceeded the quota.`,
			wantKind: KindQuota, wantFail: true, wantStatus: 429,
		},
		{
			name: "trae rate limit", status: 429,
			body:     `{"code":4011,"message":"requests have exceeded the rate limit"}`,
			wantKind: KindRateLimit, wantFail: true, wantStatus: 429,
		},
		{
			name: "workbuddy sensitive content remains request-level", status: 400, kindHint: KindInvalidRequest,
			body:     `{"code":12001,"msg":"content contains sensitive information"}`,
			wantKind: KindInvalidRequest, wantFail: false, wantStatus: 400,
		},
		{
			name: "workbuddy broken tool sequence remains request-level", status: 200, kindHint: KindInvalidRequest,
			body:     `{"code":11148,"msg":"tool calls and tool results do not match"}`,
			wantKind: KindInvalidRequest, wantFail: false, wantStatus: 400,
		},
		{
			name: "workbuddy session dead remains auth", status: 401, kindHint: KindAuth,
			body:     `{"code":12153,"msg":"Offline user session not found"}`,
			wantKind: KindAuth, wantFail: true, wantStatus: 401,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Classify(tc.status, tc.body, "", tc.kindHint, "")
			if got.Kind != tc.wantKind || got.Failover != tc.wantFail || got.Status != tc.wantStatus {
				t.Fatalf("got %+v, want kind=%s failover=%v status=%d", got, tc.wantKind, tc.wantFail, tc.wantStatus)
			}
		})
	}
}

func TestClassifyModelCatalogUnavailablePreservesDistinctCode(t *testing.T) {
	got := Classify(400, `{"error":{"message":"model_catalog_unavailable: dynamic model catalog is unavailable","code":"model_not_available"}}`, "", "", "")
	if got.Kind != KindModelNotAvailable || !got.Failover || got.Cooldown != 0 {
		t.Fatalf("got %#v", got)
	}
	if got.Status != 503 || got.Code != "model_catalog_unavailable" || got.Type != "api_error" {
		t.Fatalf("catalog outage must remain distinguishable, got %#v", got)
	}
}

func TestClassifyTraePlanLimitIsQuota(t *testing.T) {
	got := Classify(0, `{"code":1005,"message":""}`, "", "", "")
	if got.Kind != KindQuota || !got.Failover || got.Status != 429 {
		t.Fatalf("got %+v", got)
	}
}

func TestClassifyContentScreeningStaysRequestLevel(t *testing.T) {
	for _, body := range []string{"sensitive content rejected", "内容包含敏感信息"} {
		got := Classify(400, body, "", "", "")
		if got.Kind != KindInvalidRequest || got.Failover || got.Cooldown != 0 || got.Status != 400 {
			t.Fatalf("body=%q got %+v", body, got)
		}
	}
}

func TestParseRetryAfterSupportsDurationAndDateFormats(t *testing.T) {
	got := ParseRetryAfterHint("", "708.717057ms", time.Minute)
	if got < 708*time.Millisecond || got > 709*time.Millisecond {
		t.Fatalf("duration=%v", got)
	}

	future := time.Now().Add(45 * time.Second).UTC()
	for _, raw := range []string{future.Format(time.RFC3339), future.Format(http.TimeFormat)} {
		got = ParseRetryAfterHint("", raw, 0)
		if got < 40*time.Second || got > 46*time.Second {
			t.Fatalf("raw=%q date duration=%v", raw, got)
		}
	}
}

func TestParseRetryAfterSupportsUnixSecondsAndMilliseconds(t *testing.T) {
	future := time.Now().Add(45 * time.Second)
	for _, raw := range []string{
		strconv.FormatInt(future.Unix(), 10),
		strconv.FormatInt(future.UnixMilli(), 10),
	} {
		got := ParseRetryAfterHint("", raw, 0)
		if got < 40*time.Second || got > 46*time.Second {
			t.Fatalf("raw=%q duration=%v", raw, got)
		}
	}
}

func TestClassifyRateLimitUsesBodyHintAndMinimumCooldown(t *testing.T) {
	got := Classify(400, `{"error":{"code":"RESOURCE_EXHAUSTED","message":"busy","quotaResetDelay":"708.717057ms"}}`, "", "", "")
	if got.Kind != KindRateLimit || !got.Failover || got.Status != 429 || got.Cooldown != 30*time.Second {
		t.Fatalf("got %+v", got)
	}
}

func TestClassifyErrorKeepsExecutionErrorClassification(t *testing.T) {
	want := Classified{
		Kind: KindRateLimit, Status: 429, Code: "rate_limit", Type: "api_error",
		Message: "all accounts at capacity", Failover: true,
		Cooldown: 5 * time.Second, RetryAfter: 5 * time.Second,
	}
	got := ClassifyError(NewExecutionError(want, errors.New("wrapped")))
	if got != want {
		t.Fatalf("execution error was reclassified: %+v", got)
	}
}

func TestClassifyErrorUnsupportedIsNotAccountFailure(t *testing.T) {
	got := ClassifyError(providers.ErrUnsupported)
	if got.Kind != KindInvalidRequest || got.Failover || got.Cooldown != 0 || got.Status != 400 {
		t.Fatalf("ErrUnsupported classified as account failure: %+v", got)
	}
	if got.Code != providers.UnsupportedCapabilityCode {
		t.Fatalf("code=%q", got.Code)
	}
}

func TestStreamReadErrorClassifiesProviderOnce(test *testing.T) {
	original := &providers.Error{Kind: KindQuota, Status: 429, Code: "quota_exhausted", Message: "quota exhausted"}
	wrapped := fmt.Errorf("Connect trailer: %w", original)
	got := StreamReadError(wrapped)
	var executionErr *ExecutionError
	if !errors.As(got, &executionErr) {
		test.Fatalf("stream error was not classified: %T %v", got, got)
	}
	var providerErr *providers.Error
	if !errors.As(got, &providerErr) || providerErr != original || !errors.Is(got, wrapped) {
		test.Fatalf("original error chain was lost: %v", got)
	}
	want := executionErr.Classified
	if want.Kind != KindQuota || want.Status != 429 || !want.Failover || want.Cooldown <= 0 {
		test.Fatalf("classification=%+v", want)
	}
	original.Kind = KindAuth
	original.Status = 401
	if classified := ClassifyError(got); classified != want {
		test.Fatalf("classification changed with upstream error: %+v want %+v", classified, want)
	}
}

func TestStreamReadErrorPreservesExecutionErrorWrapper(test *testing.T) {
	original := errors.New("read failure")
	want := Classified{Kind: KindRateLimit, Status: 429, RetryAfter: 5 * time.Second, Model: "swe-2"}
	wrapped := fmt.Errorf("stream wrapper: %w", NewExecutionError(want, original))
	got := StreamReadError(wrapped)
	if got != wrapped || !errors.Is(got, original) || ClassifyError(got) != want {
		test.Fatalf("execution error wrapper changed: %v", got)
	}
}

func TestStreamReadErrorPreservesCancellation(test *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		for _, scenario := range []struct {
			name string
			err  error
		}{
			{"direct", cause},
			{"wrapped", fmt.Errorf("stream read: %w", cause)},
			{"joined", errors.Join(&providers.Error{Kind: KindUnavailable, Status: 502, Message: "stream closed"}, cause)},
		} {
			test.Run(cause.Error()+"/"+scenario.name, func(test *testing.T) {
				got := StreamReadError(scenario.err)
				if !errors.Is(got, cause) || !errors.Is(got, scenario.err) {
					test.Fatalf("cancellation cause was lost: %v", got)
				}
				var executionErr *ExecutionError
				if !errors.As(got, &executionErr) {
					test.Fatalf("cancellation was not classified: %T", got)
				}
				classified := ClassifyError(got)
				if classified.Kind != KindCanceled || classified.Status != 499 || classified.Failover || classified.Cooldown != 0 || classified.RetryAfter != 0 {
					test.Fatalf("cancellation classification=%+v", classified)
				}
			})
		}
	}
}

func TestObserveStreamFailureIgnoresCancellation(test *testing.T) {
	for _, failure := range []error{
		context.Canceled,
		fmt.Errorf("stream read: %w", context.DeadlineExceeded),
		&providers.Error{Kind: KindCanceled, Status: 499, Message: "canceled"},
		NewExecutionError(Classified{Kind: KindCanceled, Status: 499}, nil),
	} {
		test.Run(failure.Error(), func(test *testing.T) {
			pool := NewPool(nil, nil)
			pool.Upsert(Item{ID: "healthy"})
			before, _ := pool.ByID("healthy")
			NewChatExecutor(pool, "").ObserveStreamFailure(context.Background(), translate.ChatRequest{}, "healthy", failure, "swe-2")
			after, _ := pool.ByID("healthy")
			if after.LastKind != "" || !after.DownUntil.IsZero() || len(after.ModelDownUntil) != 0 || after.StateVersion != before.StateVersion {
				test.Fatalf("cancellation mutated pool state: %+v", after)
			}
		})
	}
}

func TestObserveStreamFailureIgnoresRequestContextDone(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "healthy"})
	before, _ := pool.ByID("healthy")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Same sentinel as ctx.Err(): requestContextDone must gate before cooldown.
	NewChatExecutor(pool, "").ObserveStreamFailure(ctx, translate.ChatRequest{}, "healthy", ctx.Err(), "swe-2")
	after, _ := pool.ByID("healthy")
	if after.LastKind != "" || !after.DownUntil.IsZero() || after.StateVersion != before.StateVersion {
		t.Fatalf("request-context cancel mutated pool: %+v", after)
	}
}

func TestClassifyErrorUpstreamEmptyNoCooldown(t *testing.T) {
	// A heartbeat-only empty upstream stream says nothing about the account's
	// health: fail over, but never cool the account down.
	err := ClassifyError(&providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Code:    "upstream_empty",
		Message: "upstream returned empty content (possible context overflow / silent reject)",
	})
	if err.Code != "upstream_empty" {
		t.Errorf("expected Code='upstream_empty', got '%s'", err.Code)
	}
	if !err.Failover {
		t.Error("expected Failover=true for upstream_empty")
	}
	if err.Cooldown != 0 {
		t.Errorf("expected Cooldown=0 for upstream_empty, got %v", err.Cooldown)
	}
	if err.RetryAfter != 0 {
		t.Errorf("expected RetryAfter=0 for upstream_empty, got %v", err.RetryAfter)
	}
	if err.Kind != accounts.KindUnavailable {
		t.Errorf("expected Kind='unavailable', got '%s'", err.Kind)
	}
	// A plain unavailable error keeps its default cooldown so only the
	// upstream_empty special case is exempt.
	generic := ClassifyError(&providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Message: "connection reset by peer",
	})
	if generic.Cooldown <= 0 {
		t.Errorf("expected generic unavailable to keep cooldown, got %v", generic.Cooldown)
	}
}

// TestClassifyErrorStreamTruncatedNoCooldown pins the Command Code fix: a stream
// the upstream cut after delivering content is not an account fault. Cooldown
// must be exactly zero, because any positive value is lifted to the 30s backoff
// floor (nextBackoffCooldown) and one cut stream then freezes a single-account
// route behind "all accounts are cooling down".
func TestClassifyErrorStreamTruncatedNoCooldown(t *testing.T) {
	err := ClassifyError(&providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Code:    providers.CodeStreamTruncated,
		Message: "command code stream ended before a terminal event (532 events, 122605 bytes, last type \"message\", content=true)",
	})
	if err.Kind != accounts.KindUnavailable {
		t.Errorf("kind = %q, want %q", err.Kind, accounts.KindUnavailable)
	}
	if err.Code != providers.CodeStreamTruncated {
		t.Errorf("code = %q, want %q", err.Code, providers.CodeStreamTruncated)
	}
	if !err.Failover {
		t.Error("expected Failover=true so another account can serve the turn")
	}
	if err.Cooldown != 0 {
		t.Errorf("cooldown = %v, want 0 (any positive value is lifted to the 30s floor)", err.Cooldown)
	}
	if err.RetryAfter != 0 {
		t.Errorf("retry-after = %v, want 0", err.RetryAfter)
	}
}

// TestStreamReadErrorPreservesTruncatedCode guards the streaming path: the
// gateway wraps the pipe error with StreamReadError, which unwraps provider
// errors today. If that changed, the code would be lost and the account would be
// cooled down again.
func TestStreamReadErrorPreservesTruncatedCode(t *testing.T) {
	wrapped := StreamReadError(&providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Code:    providers.CodeStreamTruncated,
		Message: "command code stream ended before a terminal event",
	})
	classified := ClassifyError(wrapped)
	if classified.Code != providers.CodeStreamTruncated {
		t.Fatalf("code = %q, want %q", classified.Code, providers.CodeStreamTruncated)
	}
	if classified.Cooldown != 0 {
		t.Errorf("cooldown = %v, want 0 after wrapping", classified.Cooldown)
	}
}

// TestStreamTruncationDoesNotCoolPool is the end-to-end assertion the fix exists
// for: observing a truncation on the only account must leave it routable, so the
// very next pick succeeds instead of returning "all accounts are cooling down".
func TestStreamTruncationDoesNotCoolPool(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "only", Provider: "command", Region: "global", Models: []string{"deepseek/deepseek-v4.1-flash"}})
	ex := NewChatExecutor(pool, "")
	ex.ObserveStreamFailure(context.Background(), translate.ChatRequest{}, "only", &providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  http.StatusBadGateway,
		Code:    providers.CodeStreamTruncated,
		Message: "command code stream ended before a terminal event",
	}, "deepseek/deepseek-v4.1-flash")

	item, ok := pool.ByID("only")
	if !ok {
		t.Fatal("account vanished from the pool")
	}
	if !item.DownUntil.IsZero() {
		t.Fatalf("account cooled down until %v", item.DownUntil)
	}
	if len(item.ModelDownUntil) != 0 {
		t.Fatalf("model cooled down: %v", item.ModelDownUntil)
	}
	if retryAfter := pool.RetryAfter(item, "deepseek/deepseek-v4.1-flash", nil); retryAfter > 0 {
		t.Fatalf("pool still reports retry-after %v for the truncated account", retryAfter)
	}
}

// A streaming first-byte timeout is an upstream hang: the client request is
// still alive, the upstream just never sent a response head. It must classify
// as unavailable with failover so the next eligible account serves the turn,
// without inventing a cooldown clock (local guards must not look like upstream
// rate limits).
func TestClassifyErrorFirstByteTimeoutFailsOver(t *testing.T) {
	err := fmt.Errorf("%w: no response head within 1m0s", providers.ErrFirstByteTimeout)
	got := ClassifyError(err)
	if got.Kind != accounts.KindUnavailable {
		t.Fatalf("Kind=%s, want %s", got.Kind, accounts.KindUnavailable)
	}
	if !got.Failover {
		t.Fatalf("Failover=false, want true")
	}
	if got.Cooldown != 0 {
		t.Fatalf("Cooldown=%s, want 0 (no invented cool)", got.Cooldown)
	}
	if got.RetryAfter != 10*time.Second {
		t.Fatalf("RetryAfter=%s, want 10s", got.RetryAfter)
	}
	if got.Code != "first_byte_timeout" {
		t.Fatalf("Code=%q, want first_byte_timeout", got.Code)
	}
}

// A plain client cancel must not be reclassified as a first-byte timeout; the
// executor skips failover and cooldown for cancellations.
func TestClassifyErrorContextCanceledStaysCanceled(t *testing.T) {
	got := ClassifyError(context.Canceled)
	if got.Kind != accounts.KindCanceled || got.Failover {
		t.Fatalf("got Kind=%s Failover=%v, want %s/false", got.Kind, got.Failover, accounts.KindCanceled)
	}
}

func TestClassifyErrorRedactsCredentialShapesInMessage(t *testing.T) {
	err := &providers.Error{
		Kind:    accounts.KindUnavailable,
		Status:  502,
		Message: "upstream boom Authorization: Bearer sk-live-ABCDEFGHijklmnop",
	}
	got := ClassifyError(err)
	if strings.Contains(got.Message, "sk-live-ABCDEFGHijklmnop") {
		t.Fatalf("ClassifyError leaked credential: %q", got.Message)
	}
	if !strings.Contains(got.Message, "Bearer [redacted]") && !strings.Contains(got.Message, "sk-[redacted]") {
		t.Fatalf("ClassifyError missing redaction: %q", got.Message)
	}
}
