package versionfeed

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeAndNewerThan(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"2.10.0", "2.4.0", true},
		{"v2.191.3", "2.176.0", true},
		{"1.96.0", "1.96.2", false},
		{"1.2", "1.1.9", true},
		{"2.0.0-beta.1", "2.0.0", false}, // prerelease core equal, suffix dropped
	}
	for _, tc := range cases {
		if got := newerThan(tc.a, tc.b); got != tc.want {
			t.Errorf("newerThan(%q,%q)=%v want %v", tc.a, tc.b, got, tc.want)
		}
	}
	if _, err := Normalize("not-a-version"); err == nil {
		t.Fatal("expected invalid version error")
	}
}

func TestGetFallbackEnvOverrideAndReject(t *testing.T) {
	t.Setenv("CLI2API_TEST_PROVIDER_VERSION", "9.9.9")
	m := New()
	m.Register("test-provider", "1.0.0", nil)
	if got := m.Get("test-provider"); got != "9.9.9" {
		t.Fatalf("env override = %q", got)
	}
	if !m.IsExplicit("test-provider") {
		t.Fatal("expected explicit pin")
	}

	t.Setenv("CLI2API_TEST_PROVIDER_VERSION", "")
	m2 := New()
	m2.Register("test-provider", "1.0.0", nil)
	if got := m2.Get("test-provider"); got != "1.0.0" {
		t.Fatalf("fallback = %q", got)
	}
	m2.ReportCatalogResult("test-provider", "2.0.0", true)
	if got := m2.Get("test-provider"); got != "2.0.0" {
		t.Fatalf("success promotion = %q", got)
	}
	m2.ReportCatalogResult("test-provider", "2.0.0", false)
	if got := m2.Get("test-provider"); got != "1.0.0" {
		t.Fatalf("rejected candidate should return fallback, got %q", got)
	}
}

func TestRejectedCooldownExpires(t *testing.T) {
	m := New()
	m.Register("k", "1.0.0", nil)
	m.mu.Lock()
	c := m.channels["k"]
	c.rejected["2.0.0"] = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	if got := m.Get("k"); got != "1.0.0" {
		t.Fatalf("expired rejection should be cleared and fallback used, got %q", got)
	}
}

func TestNPMSourceNilClientNoFollowRedirect(t *testing.T) {
	hits := atomic.Int32{}
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"version":"9.9.9"}`))
	}))
	defer final.Close()

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, final.URL+"/pkg/latest", http.StatusFound)
	}))
	defer redir.Close()

	src := NPMSource{Package: "pkg", BaseURL: redir.URL} // nil Client
	_, err := src.Latest(context.Background())
	if err == nil {
		t.Fatal("nil-client NPMSource must not follow redirects to a 200 body")
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("hits=%d want 1 (redirect response only)", got)
	}
}

func TestNPMFeedRefreshMonotonic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"2.10.0"}`))
	}))
	defer srv.Close()

	src := NPMSource{Package: "@scope/kimi", BaseURL: srv.URL, Client: srv.Client()}
	if info, err := src.Latest(context.Background()); err != nil || info.Version != "2.10.0" {
		t.Fatalf("npm source = %+v, %v", info, err)
	}

	m := New()
	m.Register("kimi", "2.4.0", src)
	if err := m.Refresh(context.Background(), "kimi"); err != nil {
		t.Fatal(err)
	}
	if got := m.Get("kimi"); got != "2.10.0" {
		t.Fatalf("refreshed version = %q", got)
	}

	// Older feed must not move current backwards.
	m.Register("kimi-old", "2.4.0", SourceFunc(func(ctx context.Context) (VersionInfo, error) {
		return VersionInfo{Version: "2.0.0"}, nil
	}))
	if err := m.Refresh(context.Background(), "kimi-old"); err != nil {
		t.Fatal(err)
	}
	if got := m.Get("kimi-old"); got != "2.4.0" {
		t.Fatalf("older feed must not downgrade, got %q", got)
	}
}

func TestEnvNames(t *testing.T) {
	if got := EnvName("workbuddy-cn"); got != "CLI2API_WORKBUDDY_CN_VERSION" {
		t.Fatal(got)
	}
	if got := EnvCodeName("trae_global"); got != "CLI2API_TRAE_GLOBAL_CODE" {
		t.Fatal(got)
	}
}

func TestRefreshFailureRetriesSoon(t *testing.T) {
	m := New()
	m.Register("k", "1.0.0", SourceFunc(func(ctx context.Context) (VersionInfo, error) {
		return VersionInfo{}, errors.New("feed down")
	}))
	if err := m.Refresh(context.Background(), "k"); err == nil {
		t.Fatal("expected feed error")
	}
	m.mu.Lock()
	next := m.channels["k"].nextCheck
	lastErr := m.channels["k"].lastErr
	m.mu.Unlock()
	if lastErr == "" {
		t.Fatal("expected last error recorded")
	}
	if wait := time.Until(next); wait > 2*FailureRetry {
		t.Fatalf("failure backoff too long: %v", wait)
	}
}

func TestWarmAsyncIsSingleFlight(t *testing.T) {
	var calls atomic.Int32
	m := New()
	m.Register("k", "1.0.0", SourceFunc(func(ctx context.Context) (VersionInfo, error) {
		calls.Add(1)
		time.Sleep(50 * time.Millisecond)
		return VersionInfo{Version: "1.0.1"}, nil
	}))
	for i := 0; i < 20; i++ {
		m.WarmAsync("k")
	}
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("feed calls = %d, want 1", got)
	}
}

func TestVerifiedClearsWhenCandidateRejected(t *testing.T) {
	m := New()
	m.Register("k", "1.0.0", nil)
	m.MarkVerified("k", "2.0.0")
	if !m.IsVerified("k", "2.0.0") {
		t.Fatal("expected verified")
	}
	m.ReportCatalogResult("k", "2.0.0", false)
	if m.IsVerified("k", "2.0.0") {
		t.Fatal("rejection must clear verification")
	}
}

func TestRefreshPromotesCodeAndClearsVerification(t *testing.T) {
	m := New()
	m.Register("k", "1.0.0", SourceFunc(func(ctx context.Context) (VersionInfo, error) {
		return VersionInfo{Version: "1.1.0", Code: "20261215"}, nil
	}), WithCode("20260101"))
	m.MarkVerified("k", "1.0.0")
	if got := m.Code("k"); got != "20260101" {
		t.Fatalf("fallback code = %q", got)
	}
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if got := m.Code("k"); got != "20261215" {
		t.Fatalf("promoted code = %q", got)
	}
	if m.IsVerified("k", "1.1.0") {
		t.Fatal("a newly promoted version must not inherit verification")
	}
}

func TestRefreshPromoteHookFiresOnce(t *testing.T) {
	m := New()
	var gotChannel, gotVersion string
	var calls int
	m.SetPromoteHook(func(channel, version string) {
		calls++
		gotChannel, gotVersion = channel, version
	})
	m.Register("k", "1.0.0", SourceFunc(func(ctx context.Context) (VersionInfo, error) {
		return VersionInfo{Version: "2.0.0"}, nil
	}))
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || gotChannel != "k" || gotVersion != "2.0.0" {
		t.Fatalf("hook calls=%d channel=%q version=%q", calls, gotChannel, gotVersion)
	}
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("same version must not re-fire hook, calls=%d", calls)
	}
}

func TestNPMPrereleaseIsNotPromoted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"2.5.0-beta.1"}`))
	}))
	defer srv.Close()

	src := NPMSource{Package: "@scope/kimi", BaseURL: srv.URL, Client: srv.Client()}
	m := New()
	m.Register("kimi", "2.4.0", src)
	if err := m.Refresh(context.Background(), "kimi"); err != nil {
		t.Fatal(err)
	}
	if got := m.Get("kimi"); got != "2.4.0" {
		t.Fatalf("npm prerelease must not be promoted, got %q", got)
	}
}

func TestPrereleaseFeedIsIgnored(t *testing.T) {
	m := New()
	m.Register("k", "2.4.0", SourceFunc(func(ctx context.Context) (VersionInfo, error) {
		return VersionInfo{Version: "2.5.0-beta.1"}, nil
	}))
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if got := m.Get("k"); got != "2.4.0" {
		t.Fatalf("prerelease must not be promoted, got %q", got)
	}
}

func TestEnvOverrideIsVerbatim(t *testing.T) {
	t.Setenv("CLI2API_TEST_PRE_VERSION", "3.0.0-rc.1")
	m := New()
	m.Register("test-pre", "1.0.0", nil)
	if got := m.Get("test-pre"); got != "3.0.0-rc.1" {
		t.Fatalf("explicit override = %q, want verbatim pin", got)
	}
}

func TestShortFallbackStaysVerbatim(t *testing.T) {
	m := New()
	m.Register("k", "1.2", nil)
	if got := m.Get("k"); got != "1.2" {
		t.Fatalf("fallback = %q, want the shipped constant", got)
	}
	// A failed report for the normalized form must not poison the fallback.
	m.ReportCatalogResult("k", "1.2.0", false)
	if got := m.Get("k"); got != "1.2" {
		t.Fatalf("fallback after report = %q", got)
	}
}
