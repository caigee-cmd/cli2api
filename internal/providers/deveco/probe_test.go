package deveco

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newDeadServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	return server
}

func TestProbeReady(t *testing.T) {
	client, store := newTestClient(t, newDeadServer(t))
	health, err := client.Probe(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if !health.Ready || !health.Hot || health.UID != "uid-1" {
		t.Fatalf("health = %+v", health)
	}
	_ = store
}

func TestProbeMissingCredential(t *testing.T) {
	client, _ := newTestClient(t, newDeadServer(t))
	client.store.(*memoryStore).credentials = map[string][]byte{}
	health, err := client.Probe(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if health.Ready || health.LastError == "" {
		t.Fatalf("missing credential health = %+v", health)
	}
}

func TestQuotaReadsEnabledSharedTokenWindows(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != usageQuotaPath {
			t.Fatalf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer access-1" {
			t.Fatalf("authorization = %q", got)
		}
		if r.Header.Get("Chat-Id") == "" || r.Header.Get("lang") != "en" {
			t.Fatalf("quota headers = %#v", r.Header)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || strings.TrimSpace(string(body)) != "{}" {
			t.Fatalf("body = %q err=%v", body, err)
		}
		_, _ = io.WriteString(w, `{
  "code": 200,
  "data": {
    "userHourly": {
      "enabled": true,
      "periodHours": 24,
      "nextResetTime": "2026-12-23 00:00:00",
      "usage": {
        "DeepSeek-V4.1-Flash-1017": {"total": 500000000, "used": 115946, "remaining": 499884054},
        "GLM-5.3": {"total": 500000000, "used": 115946, "remaining": 499884054}
      }
    },
    "userWeekly": {"enabled": false},
    "userMonthly": {
      "enabled": true,
      "periodHours": 720,
      "nextResetTime": "2027-01-01 00:00:00",
      "usage": {
        "DeepSeek-V4.1-Flash-1017": {"total": 1000, "used": 800, "remaining": 200}
      }
    }
  }
}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)

	quota, err := client.Quota(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if quota.ProviderID != "deveco" || quota.Unit != "tokens" || len(quota.Windows) != 2 {
		t.Fatalf("quota = %+v", quota)
	}
	if quota.Total != 1000 || quota.Used != 800 || quota.Remaining != 200 || quota.Percentage != 80 {
		t.Fatalf("headline = %+v, want tightest monthly window", quota)
	}
	if quota.Exceeded {
		t.Fatal("one enabled window with remaining tokens must not mark the account exhausted")
	}
	if quota.Windows[0].ResetAt != "2026-12-22T16:00:00Z" || quota.Windows[0].Remaining != 499884054 {
		t.Fatalf("daily window = %+v", quota.Windows[0])
	}
}

func TestQuotaRejectsResponseWithoutEnabledWindow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"code":200,"data":{"userHourly":{"enabled":false}}}`)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	if _, err := client.Quota(context.Background(), "acct"); err == nil {
		t.Fatal("quota without an enabled window must fail")
	}
}

func TestQuotaMapsRejectedTokenToAuthError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"token rejected"}`, http.StatusUnauthorized)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	_, err := client.Quota(context.Background(), "acct")
	if err == nil {
		t.Fatal("rejected quota token must return an error")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "re-login") {
		t.Fatalf("err = %v, want re-login guidance", err)
	}
}
