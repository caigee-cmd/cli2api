package workbuddy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkBuddyAdapterRegistersReadOnlyStatusReader(t *testing.T) {
	client := NewClient(&memStore{})
	if client.Adapter().CheckinStatus == nil {
		t.Fatal("WorkBuddy adapter must expose CheckinStatus for runtime reconciliation")
	}
}

func TestCheckinStatusReadsUpstreamWithoutClaiming(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathCheckinStatus {
			t.Fatalf("status must never claim: %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Fatalf("method=%s", r.Method)
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.TrimSpace(string(raw)) != "{}" {
			t.Fatalf("body=%q", raw)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "", "data": map[string]any{
			"active": true, "today_checked_in": true, "start_time": "2026-09-30 00:00:00",
			"end_time": "2026-12-31 23:59:59", "current_streak": 5, "points": 12.5,
		}})
	}))
	payload, _ := Credential{AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1"}.Encode()
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)

	result, err := client.CheckinStatus(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" || result.EarliestCheckin != "00:00" || result.Streak != 5 || result.RewardCredits != 12.5 {
		t.Fatalf("result=%+v", result)
	}
}

func TestCheckinStatusPendingWhenTodayMissing(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"active": true, "today_checked_in": false, "start_time": "2026-09-30 00:00:00", "current_streak": 4,
		}})
	}))
	payload, _ := Credential{AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1"}.Encode()
	_ = store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload)
	result, err := client.CheckinStatus(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "pending" || result.EarliestCheckin != "00:00" || result.Streak != 4 {
		t.Fatalf("result=%+v", result)
	}
}

func saveCheckinCredential(t *testing.T, store *memStore, domain string) {
	t.Helper()
	payload, _ := json.Marshal(Credential{
		AccessToken: "at", RefreshToken: "rt", ExpiresAt: 4102444800, Domain: domain, UID: "u1",
	})
	if err := store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload); err != nil {
		t.Fatal(err)
	}
}

func TestCheckinQueriesActivityStatusBeforeClaimAndVerifiesAfter(t *testing.T) {
	var statusCalls, claimCalls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathCheckinStatus:
			call := statusCalls.Add(1)
			if r.Method != http.MethodPost {
				t.Fatalf("status method=%s", r.Method)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"active": true, "today_checked_in": call > 1,
					"start_time": "2026-09-30 00:00:00", "current_streak": 3, "points": 12.5,
				},
			})
		case pathDailyCheckin:
			claimCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "签到成功"})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	saveCheckinCredential(t, store, DomainCN)
	result, err := client.Checkin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || result.Message != "签到成功" || result.RewardCredits != 12.5 || result.Streak != 3 || result.EarliestCheckin != "00:00" {
		t.Fatalf("result=%+v", result)
	}
	if statusCalls.Load() != 2 || claimCalls.Load() != 1 {
		t.Fatalf("status=%d claim=%d", statusCalls.Load(), claimCalls.Load())
	}
}

func TestCheckinRejectedWhenUpstreamStillReportsUnchecked(t *testing.T) {
	previous := checkinVerificationRetryDelay
	checkinVerificationRetryDelay = time.Millisecond
	t.Cleanup(func() { checkinVerificationRetryDelay = previous })
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathCheckinStatus:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"active": true, "today_checked_in": false}})
		case pathDailyCheckin:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "accepted"})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	saveCheckinCredential(t, store, DomainCN)
	if _, err := client.Checkin(context.Background(), "acc1"); err == nil || !strings.Contains(err.Error(), "today_checked_in is still false") {
		t.Fatalf("err=%v", err)
	}
}

func TestCheckinSuccessInvalidatesPreClaimBillingCache(t *testing.T) {
	var statusCalls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathCheckinStatus:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"active": true, "today_checked_in": statusCalls.Add(1) > 1}})
		case pathDailyCheckin:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	saveCheckinCredential(t, store, DomainCN)
	client.rememberUserResource("acc1", "at", []byte("stale"), http.StatusOK)
	if _, err := client.Checkin(context.Background(), "acc1"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := client.cachedUserResource("acc1", "at"); ok {
		t.Fatal("successful claim left the pre-claim billing snapshot cached")
	}
}

func TestCheckinUnknownWhenPostClaimVerificationUnavailable(t *testing.T) {
	previous := checkinVerificationRetryDelay
	checkinVerificationRetryDelay = time.Millisecond
	t.Cleanup(func() { checkinVerificationRetryDelay = previous })
	var statusCalls, claimCalls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathCheckinStatus:
			if statusCalls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"active": true, "today_checked_in": false}})
				return
			}
			http.Error(w, "status unavailable", http.StatusBadGateway)
		case pathDailyCheckin:
			claimCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "accepted"})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	saveCheckinCredential(t, store, DomainCN)
	result, err := client.Checkin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "unknown" || claimCalls.Load() != 1 || statusCalls.Load() != 3 {
		t.Fatalf("result=%+v status=%d claim=%d", result, statusCalls.Load(), claimCalls.Load())
	}
}

func TestBillingCacheInvalidationFencesInflightWrite(t *testing.T) {
	client := NewClient(&memStore{})
	generation := client.userResourceGeneration("acc1", "at")
	client.invalidateUserResource("acc1", "at")
	client.rememberUserResourceAtGeneration("acc1", "at", []byte("stale"), http.StatusOK, generation)
	if _, _, ok := client.cachedUserResource("acc1", "at"); ok {
		t.Fatal("pre-invalidation fetch repopulated the billing cache")
	}
}

func TestCheckinUsesRotatedTokenForVerification(t *testing.T) {
	var statusCalls atomic.Int32
	var store *memStore
	client, createdStore := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathCheckinStatus:
			call := statusCalls.Add(1)
			want := "Bearer at-old"
			if call > 1 {
				want = "Bearer at-new"
			}
			if got := r.Header.Get("Authorization"); got != want {
				t.Errorf("status authorization = %q, want %q", got, want)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
				"active": true, "today_checked_in": call > 1, "current_streak": 2, "points": 8.0,
			}})
		case pathDailyCheckin:
			if got := r.Header.Get("Authorization"); got != "Bearer at-old" {
				t.Errorf("claim authorization = %q", got)
			}
			payload, _ := Credential{AccessToken: "at-new", RefreshToken: "rt-new", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1"}.Encode()
			if err := store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload); err != nil {
				t.Fatal(err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	store = createdStore
	payload, _ := Credential{AccessToken: "at-old", RefreshToken: "rt-old", ExpiresAt: 4102444800, Domain: DomainCN, UID: "u1"}.Encode()
	if err := store.SaveCredentialPayload(context.Background(), "acc1", CredentialFormat, payload); err != nil {
		t.Fatal(err)
	}
	result, err := client.Checkin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || result.Streak != 2 || result.RewardCredits != 8 {
		t.Fatalf("result=%+v", result)
	}
}

func TestCheckinStatusMissingTodayFlagIsUnknown(t *testing.T) {
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != pathCheckinStatus {
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"active": true},
		})
	}))
	saveCheckinCredential(t, store, DomainCN)
	result, err := client.CheckinStatus(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "unknown" {
		t.Fatalf("missing today_checked_in must stay unknown: %+v", result)
	}
}

func TestCheckinMissingTodayFlagClaimsAndRequiresExplicitVerification(t *testing.T) {
	var statusCalls, claimCalls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case pathCheckinStatus:
			if statusCalls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"active": true}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"active": true, "today_checked_in": true, "current_streak": 1, "points": 5}})
		case pathDailyCheckin:
			claimCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "msg": "ok"})
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.Path)
		}
	}))
	saveCheckinCredential(t, store, DomainCN)
	result, err := client.Checkin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "success" || claimCalls.Load() != 1 || statusCalls.Load() != 2 {
		t.Fatalf("result=%+v status=%d claim=%d", result, statusCalls.Load(), claimCalls.Load())
	}
}
func TestCheckinInactiveActivitySkipsWithoutClaim(t *testing.T) {
	var claimCalls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathCheckinStatus {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"active": false, "today_checked_in": false},
			})
			return
		}
		if r.URL.Path == pathDailyCheckin {
			claimCalls.Add(1)
		}
	}))
	saveCheckinCredential(t, store, DomainCN)
	result, err := client.Checkin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "skipped" || claimCalls.Load() != 0 {
		t.Fatalf("result=%+v claim=%d", result, claimCalls.Load())
	}
}

func TestCheckinStatusAlreadyCheckedInSkipsClaim(t *testing.T) {
	var claimCalls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == pathCheckinStatus {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"active": true, "today_checked_in": true},
			})
			return
		}
		if r.URL.Path == pathDailyCheckin {
			claimCalls.Add(1)
		}
	}))
	saveCheckinCredential(t, store, DomainCN)
	client.rememberUserResource("acc1", "at", []byte("stale"), http.StatusOK)
	result, err := client.Checkin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "already" || claimCalls.Load() != 0 {
		t.Fatalf("result=%+v claim=%d", result, claimCalls.Load())
	}
	if _, _, ok := client.cachedUserResource("acc1", "at"); ok {
		t.Fatal("already-checked path left the pre-status billing snapshot cached")
	}
}

func TestCheckinGlobalSkipsBeforeAnyRequest(t *testing.T) {
	var calls atomic.Int32
	client, store := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	saveCheckinCredential(t, store, DomainGlobal)
	store.region = "global"
	result, err := client.Checkin(context.Background(), "acc1")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "skipped" || calls.Load() != 0 {
		t.Fatalf("result=%+v calls=%d", result, calls.Load())
	}
}
