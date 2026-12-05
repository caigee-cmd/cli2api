package kiro

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

func skipVersionFetch(t *testing.T) {
	t.Helper()
	versionRefresh.Lock()
	prevAt, prevTTL := versionRefresh.at, versionRefresh.ttl
	versionRefresh.at = time.Now()
	versionRefresh.ttl = time.Hour
	versionRefresh.Unlock()
	t.Cleanup(func() {
		versionRefresh.Lock()
		versionRefresh.at, versionRefresh.ttl = prevAt, prevTTL
		versionRefresh.Unlock()
	})
}

func TestFetchOverageReadsAWSSwitch(t *testing.T) {
	skipVersionFetch(t)
	var gotProfile string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/getUsageLimits" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		gotProfile = r.URL.Query().Get("profileArn")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"overageConfiguration": map[string]any{"overageStatus": "DISABLED"},
			"subscriptionInfo":     map[string]any{"overageCapability": "OVERAGE_CAPABLE", "subscriptionTitle": "KIRO PRO+"},
			"usageBreakdownList": []map[string]any{{
				"resourceType": "CREDIT", "overageCap": 50, "overageRate": 0.04, "currentOverages": 1.25,
			}},
		})
	}))
	defer server.Close()
	defer setTestHosts(server.URL)()
	client := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "access-1", AuthMethod: "builder_id", Region: "us-east-1",
	})}, http: server.Client()}

	snap, err := client.FetchOverage(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != "DISABLED" || !snap.Capable() || snap.Cap != 50 || snap.Rate != 0.04 || snap.Current != 1.25 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if gotProfile != builderIDProfileArn {
		t.Fatalf("profile = %s", gotProfile)
	}
}

func TestSetOveragePostsPreferenceAndForcesStatus(t *testing.T) {
	skipVersionFetch(t)
	var posted string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/setUserPreference":
			raw, _ := io.ReadAll(r.Body)
			posted = string(raw)
			w.WriteHeader(http.StatusOK)
		case "/getUsageLimits":
			// AWS can lag behind the write. The client must still report the
			// status it just sent.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"overageConfiguration": map[string]any{"overageStatus": "DISABLED"},
				"subscriptionInfo":     map[string]any{"overageCapability": "OVERAGE_CAPABLE"},
				"usageBreakdownList": []map[string]any{{
					"resourceType": "CREDIT", "overageCap": 50, "overageRate": 0.04, "currentOverages": 0,
				}},
			})
		default:
			t.Fatalf("path = %s", r.URL.Path)
		}
	}))
	defer server.Close()
	defer setTestHosts(server.URL)()
	client := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "access-1", AuthMethod: "builder_id", Region: "us-east-1",
	})}, http: server.Client()}

	snap, err := client.SetOverage(context.Background(), "acct", true)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != "ENABLED" || snap.Cap != 50 {
		t.Fatalf("snapshot = %+v", snap)
	}
	if !strings.Contains(posted, `"overageStatus":"ENABLED"`) || !strings.Contains(posted, builderIDProfileArn) {
		t.Fatalf("posted = %s", posted)
	}
}

func TestSetOverageRefusesIncapableSubscription(t *testing.T) {
	skipVersionFetch(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/getUsageLimits" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"overageConfiguration": map[string]any{"overageStatus": "DISABLED"},
			"subscriptionInfo":     map[string]any{"overageCapability": "NOT_CAPABLE"},
		})
	}))
	defer server.Close()
	defer setTestHosts(server.URL)()
	client := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "access-1", AuthMethod: "builder_id", Region: "us-east-1",
	})}, http: server.Client()}

	_, err := client.SetOverage(context.Background(), "acct", true)
	if !errors.Is(err, providers.ErrOverageUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestSetOverageStopsWhenCapabilityReadFails(t *testing.T) {
	skipVersionFetch(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/getUsageLimits" {
			t.Fatalf("write continued after a failed read: %s", r.URL.Path)
		}
		http.Error(w, "unavailable", http.StatusBadGateway)
	}))
	defer server.Close()
	defer setTestHosts(server.URL)()
	client := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "access-1", AuthMethod: "builder_id", Region: "us-east-1",
	})}, http: server.Client()}

	_, err := client.SetOverage(context.Background(), "acct", true)
	if err == nil {
		t.Fatal("expected the pre-write read to fail the set")
	}
}

func TestSetOverageKeepsFiguresWhenRereadFails(t *testing.T) {
	skipVersionFetch(t)
	gets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/getUsageLimits":
			gets++
			if gets > 1 {
				http.Error(w, "lag", http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"overageConfiguration": map[string]any{"overageStatus": "DISABLED"},
				"subscriptionInfo":     map[string]any{"overageCapability": "OVERAGE_CAPABLE"},
				"usageBreakdownList": []map[string]any{{
					"resourceType": "CREDIT", "overageCap": 50, "overageRate": 0.04, "currentOverages": 1.25,
				}},
			})
		case "/setUserPreference":
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("path = %s", r.URL.Path)
		}
	}))
	defer server.Close()
	defer setTestHosts(server.URL)()
	client := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "access-1", AuthMethod: "builder_id", Region: "us-east-1",
	})}, http: server.Client()}

	snap, err := client.SetOverage(context.Background(), "acct", true)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != "ENABLED" || snap.Cap != 50 || snap.Rate != 0.04 || snap.Current != 1.25 {
		t.Fatalf("snapshot = %+v", snap)
	}
}

func TestCanSetOverageRejectsAPIKey(t *testing.T) {
	apiKey := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "ksk_test", AuthMethod: "api_key", Region: "us-east-1",
	})}}
	if apiKey.CanSetOverage(context.Background(), "acct") {
		t.Fatal("api key reported writable")
	}
	builder := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "access-1", AuthMethod: "builder_id", Region: "us-east-1",
	})}}
	if !builder.CanSetOverage(context.Background(), "acct") {
		t.Fatal("builder id reported read-only")
	}
}

func TestSetOverageRefusesAPIKeyWithoutProfile(t *testing.T) {
	skipVersionFetch(t)
	client := &Client{store: &memStore{payload: mustCred(t, Credential{
		AccessToken: "ksk_test", AuthMethod: "api_key", Region: "us-east-1",
	})}, http: http.DefaultClient}

	_, err := client.SetOverage(context.Background(), "acct", true)
	if !errors.Is(err, providers.ErrOverageUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestQuotaSnapshotCarriesOverageSwitch(t *testing.T) {
	usage := usageLimits{
		OverageConfiguration: &struct {
			OverageStatus string `json:"overageStatus"`
		}{OverageStatus: "ENABLED"},
		SubscriptionInfo: &struct {
			SubscriptionName  string `json:"subscriptionName"`
			SubscriptionTitle string `json:"subscriptionTitle"`
			SubscriptionType  string `json:"subscriptionType"`
			OverageCapability string `json:"overageCapability"`
		}{OverageCapability: "OVERAGE_CAPABLE"},
		UsageBreakdownList: []usageBreakdown{{
			ResourceType: "CREDIT", CurrentUsage: 10, UsageLimit: 100,
			OverageCap: 50, OverageRate: 0.04, CurrentOverages: 2,
		}},
	}
	quota := quotaFromUsage(usage, time.Now().UTC())
	if quota.Overage == nil || quota.Overage.Status != "ENABLED" || quota.Overage.Rate != 0.04 || quota.Overage.Current != 2 {
		t.Fatalf("overage = %+v", quota.Overage)
	}
}

func TestSnapshotReadsPrecisionOnlyOverageFigures(t *testing.T) {
	raw := `{
		"overageConfiguration": {"overageStatus": "ENABLED"},
		"subscriptionInfo": {"overageCapability": "OVERAGE_CAPABLE"},
		"usageBreakdownList": [{
			"resourceType": "CREDIT",
			"overageRate": 0.04,
			"overageCapWithPrecision": 200,
			"currentOveragesWithPrecision": 80.5
		}]
	}`
	var usage usageLimits
	if err := json.Unmarshal([]byte(raw), &usage); err != nil {
		t.Fatal(err)
	}
	snap := snapshotFromUsage(usage, time.Now())
	if snap.Cap != 200 || snap.Rate != 0.04 || snap.Current != 80.5 {
		t.Fatalf("snapshot = %+v", snap)
	}
}
