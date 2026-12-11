package custom

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseNewAPITokenScalesQuotaIntoCredits(t *testing.T) {
	body := []byte(`{"code":true,"data":{"object":"token_usage","total_granted":1500000,"total_used":500000,"total_available":1000000,"unlimited_quota":false}}`)
	info, ok := parseNewAPIToken(body, func(raw float64) float64 { return raw / defaultNewAPIQuotaPerUnit }, time.Now().UTC())
	if !ok || info == nil {
		t.Fatal("token usage was not recognized")
	}
	if info.Remaining != 2 || info.Used != 1 || info.Total != 3 || info.Unit != "credits" || info.Exceeded {
		t.Fatalf("quota = %+v", info)
	}
}

func TestParseNewAPIUnlimitedWithoutNumbers(t *testing.T) {
	body := []byte(`{"code":true,"data":{"total_granted":0,"total_used":0,"total_available":0,"unlimited_quota":true}}`)
	info, ok := parseNewAPIToken(body, func(raw float64) float64 { return raw }, time.Now().UTC())
	if !ok || info == nil || len(info.Windows) != 1 || info.Windows[0].Label != "Unlimited" || info.Exceeded {
		t.Fatalf("unlimited = %+v ok=%v", info, ok)
	}
}

func TestParseBillingShapes(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	classic, ok := parseBilling(
		[]byte(`{"object":"billing_subscription","soft_limit_usd":12.5,"hard_limit_usd":20}`),
		[]byte(`{"object":"list","total_usage":750}`),
		now,
	)
	if !ok || classic.Remaining != 12.5 || classic.Total != 20 || classic.Used != 7.5 {
		t.Fatalf("one-api billing = %+v ok=%v", classic, ok)
	}
	current, ok := parseBilling(
		[]byte(`{"object":"billing_subscription","soft_limit_usd":10,"hard_limit_usd":10}`),
		[]byte(`{"object":"list","total_usage":250}`),
		now,
	)
	if !ok || current.Remaining != 7.5 || current.Used != 2.5 || current.Total != 10 {
		t.Fatalf("new-api billing = %+v ok=%v", current, ok)
	}
	unlimited, ok := parseBilling([]byte(`{"soft_limit_usd":100000000,"hard_limit_usd":100000000}`), nil, now)
	if !ok || unlimited == nil || len(unlimited.Windows) != 1 {
		t.Fatalf("unlimited billing = %+v ok=%v", unlimited, ok)
	}
}

func TestParseRelayAndVendorBalances(t *testing.T) {
	now := time.Now().UTC()
	sub, ok := parseSub2APIUsage([]byte(`{"isValid":true,"remaining":8.8,"quota":{"used":1.2,"limit":10,"unit":"USD"}}`), now)
	if !ok || sub.Remaining != 8.8 || sub.Used != 1.2 || sub.Total != 10 || sub.Unit != "credits" {
		t.Fatalf("sub2api = %+v ok=%v", sub, ok)
	}
	deepseek, ok := parseBalance([]byte(`{"is_available":true,"balance_infos":[{"currency":"CNY","total_balance":"10.00","granted_balance":"0","topped_up_balance":"10.00"}]}`), now)
	if !ok || deepseek.Remaining != 10 || deepseek.Exceeded {
		t.Fatalf("deepseek = %+v ok=%v", deepseek, ok)
	}
	silicon, ok := parseUserInfo([]byte(`{"code":20000,"data":{"balance":"1.50","totalBalance":"10"}}`), now)
	if !ok || silicon.Remaining != 1.5 || silicon.Total != 10 || silicon.Used != 8.5 {
		t.Fatalf("siliconflow = %+v ok=%v", silicon, ok)
	}
	router, ok := parseCredits([]byte(`{"data":{"total_credits":50,"total_usage":12.5}}`), now)
	if !ok || router.Remaining != 37.5 || router.Used != 12.5 || router.Total != 50 {
		t.Fatalf("openrouter = %+v ok=%v", router, ok)
	}
	if _, ok := parseBalance([]byte(`{"object":"list","data":[{"id":"gpt-4o"}]}`), now); ok {
		t.Fatal("a model list must not be read as a balance")
	}
}

func TestQuotaUsesSelectedTemplate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"balance": 4.5}`))
	}))
	defer server.Close()
	client, accountID, _ := newTestClient(Credential{
		BaseURL: server.URL + "/v1", APIKey: "sk-test",
		Usage: UsageQuery{Enabled: true, Template: TemplateGeneric},
	})
	info, err := client.Quota(t.Context(), accountID)
	if err != nil || info == nil || info.Remaining != 4.5 || info.Total != 4.5 || info.Unit != "balance" {
		t.Fatalf("quota: %v %+v", err, info)
	}
}

func TestQuotaCustomScript(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/wallet" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"left":"9"}}`))
	}))
	defer server.Close()
	script := `({
	  request: { url: "{{baseUrl}}/wallet", method: "POST", headers: { "Authorization": "Bearer {{apiKey}}" }, body: "{}" },
	  extractor: function(response) {
	    return { isValid: true, remaining: Number(response.data.left), unit: "credits" };
	  }
	})`
	client, accountID, _ := newTestClient(Credential{
		BaseURL: server.URL + "/v1", APIKey: "sk-test",
		Usage: UsageQuery{Enabled: true, Template: TemplateCustom, Script: script},
	})
	info, err := client.Quota(t.Context(), accountID)
	if err != nil || info == nil || info.Remaining != 9 {
		t.Fatalf("quota: %v %+v", err, info)
	}
}

func TestQuotaStaysUnknownUntilEnabled(t *testing.T) {
	client, accountID, _ := newTestClient(Credential{BaseURL: "http://127.0.0.1:9", APIKey: "sk-test"})
	info, err := client.Quota(t.Context(), accountID)
	if err != nil || info != nil {
		t.Fatalf("disabled query = %+v err=%v", info, err)
	}
}
