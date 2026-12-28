package codex

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type raceStore struct {
	mu       sync.Mutex
	items    map[string][]byte
	observed []string
	saveErr  error
}

func (s *raceStore) Get(context.Context, string) (accounts.Account, error) {
	return accounts.Account{Provider: "codex", ProviderRegion: "global"}, nil
}
func (s *raceStore) LoadCredentialPayload(_ context.Context, accountID string) (string, []byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	payload, ok := s.items[accountID]
	if !ok {
		return "", nil, accounts.ErrAccountNotFound
	}
	return CredentialFormat, append([]byte(nil), payload...), nil
}
func (s *raceStore) SaveCredentialPayload(_ context.Context, accountID, _ string, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	if s.items == nil {
		s.items = map[string][]byte{}
	}
	s.items[accountID] = append([]byte(nil), payload...)
	return nil
}
func (s *raceStore) Observe(_ context.Context, id, remoteUID, status, lastError, lastKind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observed = append(s.observed, strings.Join([]string{id, remoteUID, status, lastError, lastKind}, "|"))
	return nil
}

type codexRoundTripFunc func(*http.Request) (*http.Response, error)

func (f codexRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRefreshCredentialReusesPeerRotatedTokens(t *testing.T) {
	rotated := Credential{
		AccessToken:  "access-2",
		RefreshToken: "refresh-2",
		AccountID:    "acct",
		AuthMethod:   AuthMethodCLI,
		ExpiresAt:    time.Now().Add(10 * 24 * time.Hour).Unix(),
	}
	payload, err := rotated.Encode()
	if err != nil {
		t.Fatal(err)
	}
	store := &raceStore{items: map[string][]byte{"acc": payload}}
	client := NewClient(store)
	client.http = &http.Client{Transport: codexRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("token exchange must not run when peer already rotated")
		return nil, fmt.Errorf("unreachable")
	})}
	stale := Credential{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		AccountID:    "acct",
		AuthMethod:   AuthMethodCLI,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}
	got, err := client.refreshCredential(context.Background(), "acc", stale, stale)
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-2" || got.RefreshToken != "refresh-2" {
		t.Fatalf("got %+v", got)
	}
	if len(store.observed) != 0 {
		t.Fatalf("unexpected observe: %v", store.observed)
	}
}

func TestRefreshCredentialNetworkErrorDoesNotMarkLoginRequired(t *testing.T) {
	cred := Credential{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		AccountID:    "acct",
		AuthMethod:   AuthMethodCLI,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}
	payload, _ := cred.Encode()
	store := &raceStore{items: map[string][]byte{"acc": payload}}
	client := NewClient(store)
	client.http = &http.Client{Transport: codexRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("connection refused")
	})}
	_, err := client.refreshCredential(context.Background(), "acc", cred, cred)
	if err == nil {
		t.Fatal("expected network error")
	}
	if len(store.observed) != 0 {
		t.Fatalf("network failure must not observe login_required: %v", store.observed)
	}
}

func TestRefreshCredentialAuthDenialMarksLoginRequired(t *testing.T) {
	cred := Credential{
		AccessToken:  "access-1",
		RefreshToken: "refresh-1",
		AccountID:    "acct",
		AuthMethod:   AuthMethodCLI,
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
	}
	payload, _ := cred.Encode()
	store := &raceStore{items: map[string][]byte{"acc": payload}}
	client := NewClient(store)
	client.http = &http.Client{Transport: codexRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       io.NopCloser(strings.NewReader(`{"error":"refresh_token_reused"}`)),
			Header:     make(http.Header),
		}, nil
	})}
	_, err := client.refreshCredential(context.Background(), "acc", cred, cred)
	if err == nil {
		t.Fatal("expected auth denial")
	}
	if len(store.observed) != 1 || !strings.Contains(store.observed[0], "login_required") {
		t.Fatalf("observe = %v", store.observed)
	}
}

func TestRefreshCredentialOuterMergeKeepsSIWC(t *testing.T) {
	dual := dualSIWCCredential()
	dual.AccessToken = "siwc-access"
	dual.RefreshToken = "siwc-refresh"
	dual.Outer = &OuterPartition{
		AccessToken:  "outer-access-1",
		RefreshToken: "outer-refresh-1",
		ExpiresAt:    time.Now().Add(48 * time.Hour).Unix(),
	}
	payload, _ := dual.Encode()
	store := &raceStore{items: map[string][]byte{"acc": payload}}
	client := NewClient(store)
	var hits atomic.Int32
	client.http = &http.Client{Transport: codexRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits.Add(1)
		body := `{"access_token":"outer-access-2","refresh_token":"outer-refresh-2","expires_in":864000,"id_token":"id.2"}`
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	})}
	effective, err := dual.EffectiveForRequest("codex-rs/0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !effective.refreshingOuter() {
		t.Fatal("expected outer partition")
	}
	got, err := client.refreshCredential(context.Background(), "acc", dual, effective)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits=%d", hits.Load())
	}
	if got.AccessToken != "siwc-access" || got.RefreshToken != "siwc-refresh" {
		t.Fatalf("SIWC partition clobbered: %+v", got)
	}
	if got.Outer == nil || got.Outer.AccessToken != "outer-access-2" || got.Outer.RefreshToken != "outer-refresh-2" {
		t.Fatalf("outer partition = %+v", got.Outer)
	}
}

func TestIsRefreshAuthDenial(t *testing.T) {
	if !isRefreshAuthDenial(fmt.Errorf("token refresh failed with status 400: refresh_token_reused")) {
		t.Fatal("expected auth denial")
	}
	if isRefreshAuthDenial(fmt.Errorf("connection refused")) {
		t.Fatal("network must not count as auth denial")
	}
}
