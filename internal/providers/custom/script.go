package custom

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/dop251/goja"
)

// builtinScripts are the CC Switch usage-query templates that apply to an
// endpoint identified only by a base URL and a key. Each script is the same
// shape a custom script must have: { request, extractor }. extractor(response)
// returns { isValid, remaining, used, total, unit, planName }.
//
// {{origin}} is scheme://host. {{baseUrl}} is the saved base with no trailing
// slash. {{apiKey}}, {{accessToken}} and {{userId}} come from the credential.
var builtinScripts = map[string]string{
	TemplateGeneric: `({
  request: { url: "{{origin}}/user/balance", method: "GET", headers: { "Authorization": "Bearer {{apiKey}}", "Accept": "application/json" } },
  extractor: function(response) {
    var infos = response && response.balance_infos;
    if (infos && infos.length) {
      var sum = 0;
      for (var i = 0; i < infos.length; i++) sum += Number(infos[i].total_balance) || 0;
      return { isValid: response.is_available !== false, remaining: sum, total: sum, used: 0, unit: "credits" };
    }
    var balance = response && (response.balance != null ? response.balance : response.total_balance);
    if (balance == null || balance === "") return { isValid: false, invalidMessage: "no balance" };
    var remaining = Number(balance);
    return { isValid: !isNaN(remaining), remaining: remaining, total: remaining, used: 0, unit: "credits" };
  }
})`,
	TemplateNewAPI: `({
  request: { url: "{{origin}}/api/user/self", method: "GET", headers: { "Authorization": "Bearer {{accessToken}}", "New-Api-User": "{{userId}}", "Accept": "application/json" } },
  extractor: function(response) {
    if (!(response && response.success && response.data)) return { isValid: false, invalidMessage: (response && response.message) || "query failed" };
    var scale = (typeof quotaPerUnit === "number" && quotaPerUnit > 0) ? quotaPerUnit : 500000;
    var data = response.data;
    return {
      isValid: true,
      planName: data.group || "Default",
      remaining: Number(data.quota) / scale,
      used: Number(data.used_quota) / scale,
      total: (Number(data.quota) + Number(data.used_quota)) / scale,
      unit: "credits"
    };
  }
})`,
	TemplateNewAPIToken: `({
  request: { url: "{{origin}}/api/usage/token/", method: "GET", headers: { "Authorization": "Bearer {{apiKey}}", "Accept": "application/json" } },
  extractor: function(response) {
    var data = (response && response.data) || response || {};
    var scale = (typeof quotaPerUnit === "number" && quotaPerUnit > 0) ? quotaPerUnit : 500000;
    if (data.unlimited_quota && !(Number(data.total_available) > 0) && !(Number(data.total_used) > 0)) {
      return { isValid: true, planName: "Unlimited" };
    }
    var remaining = Number(data.total_available);
    var used = Number(data.total_used) || 0;
    var total = Number(data.total_granted);
    if (isNaN(remaining) && isNaN(total)) return { isValid: false, invalidMessage: "no token quota" };
    if (isNaN(remaining)) remaining = total - used;
    if (!(total > 0)) total = remaining + used;
    return { isValid: true, remaining: remaining / scale, used: used / scale, total: total / scale, unit: "credits" };
  }
})`,
	TemplateSub2API: `({
  request: { url: "{{baseUrl}}".replace(/\/+$/, "").replace(/\/v1$/, "") + "/v1/usage", method: "GET", headers: { "Authorization": "Bearer {{apiKey}}", "Accept": "application/json" } },
  extractor: function(response) {
    var quota = (response && response.quota) || {};
    var result = { isValid: !response || response.isValid !== false, unit: "credits" };
    if (response && typeof response.planName === "string") result.planName = response.planName;
    if (typeof response.remaining === "number") result.remaining = response.remaining;
    if (quota.limit > 0) { result.used = quota.used; result.total = quota.limit; }
    if (!result.isValid) result.invalidMessage = response && response.status ? String(response.status) : "query failed";
    return result;
  }
})`,
	TemplateBilling: `({
  request: { url: "{{baseUrl}}".replace(/\/+$/, "").replace(/\/v1$/, "") + "/v1/dashboard/billing/subscription", method: "GET", headers: { "Authorization": "Bearer {{apiKey}}", "Accept": "application/json" } },
  usageRequest: { url: "{{baseUrl}}".replace(/\/+$/, "").replace(/\/v1$/, "") + "/v1/dashboard/billing/usage", method: "GET", headers: { "Authorization": "Bearer {{apiKey}}", "Accept": "application/json" } },
  extractor: function(response, usage) {
    if (!response) return { isValid: false, invalidMessage: "no subscription" };
    var hard = Number(response.hard_limit_usd != null ? response.hard_limit_usd : response.system_hard_limit_usd);
    var soft = Number(response.soft_limit_usd != null ? response.soft_limit_usd : hard);
    if (!(hard > 0) && !(soft > 0)) return { isValid: false, invalidMessage: "no balance" };
    if (hard >= 100000000 || soft >= 100000000) return { isValid: true, planName: "Unlimited" };
    if (hard > soft) return { isValid: true, remaining: soft, total: hard, used: hard - soft, unit: "credits" };
    var used = usage && usage.total_usage != null ? Number(usage.total_usage) / 100 : 0;
    if (!(hard > 0)) hard = soft;
    if (used > hard) used = hard;
    return { isValid: true, remaining: hard - used, total: hard, used: used, unit: "credits" };
  }
})`,
	TemplateSiliconFlow: `({
  request: { url: "{{baseUrl}}".replace(/\/+$/, "").replace(/\/v1$/, "") + "/v1/user/info", method: "GET", headers: { "Authorization": "Bearer {{apiKey}}", "Accept": "application/json" } },
  extractor: function(response) {
    var data = (response && response.data) || response || {};
    var remaining = Number(data.balance != null ? data.balance : data.chargeBalance);
    if (isNaN(remaining)) return { isValid: false, invalidMessage: "no balance" };
    var total = Number(data.totalBalance);
    if (!(total > 0) || total < remaining) total = remaining;
    return { isValid: true, remaining: remaining, total: total, used: total - remaining, unit: "credits" };
  }
})`,
	TemplateOpenRouter: `({
  request: { url: "{{baseUrl}}".replace(/\/+$/, "").replace(/\/v1$/, "") + "/v1/credits", method: "GET", headers: { "Authorization": "Bearer {{apiKey}}", "Accept": "application/json" } },
  extractor: function(response) {
    var data = (response && response.data) || response || {};
    var total = Number(data.total_credits);
    if (!(total >= 0) || isNaN(total)) return { isValid: false, invalidMessage: "no credits" };
    var used = Number(data.total_usage) || 0;
    if (used < 0) used = 0;
    if (used > total) used = total;
    return { isValid: true, remaining: total - used, total: total, used: used, unit: "credits" };
  }
})`,
}

func (c *Client) Quota(ctx context.Context, accountID string) (*providers.QuotaInfo, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !credential.Usage.Enabled {
		return nil, nil
	}
	base, err := credential.BaseURLValue()
	if err != nil {
		return nil, err
	}
	timeout := time.Duration(credential.Usage.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	return runUsageScript(ctx, client, credential, base)
}

func runUsageScript(ctx context.Context, client *http.Client, credential Credential, base string) (*providers.QuotaInfo, error) {
	source, err := usageSource(credential.Usage)
	if err != nil {
		return nil, err
	}
	origin, err := endpointOrigin(base)
	if err != nil {
		return nil, err
	}
	source = applyUsagePlaceholders(source, usageVars{
		origin: origin, baseURL: base, apiKey: credential.APIKey,
		accessToken: firstNonEmpty(credential.Usage.AccessToken, credential.APIKey),
		userID:      credential.Usage.UserID,
	})
	program, err := compileUsageProgram(source)
	if err != nil {
		return nil, err
	}
	primary, err := usageSend(ctx, client, program.request)
	if err != nil {
		return nil, err
	}
	var secondary *usageHTTPResult
	if program.usageRequest != nil && strings.TrimSpace(program.usageRequest.URL) != "" {
		got, err := usageSend(ctx, client, *program.usageRequest)
		if err != nil {
			return nil, err
		}
		secondary = &got
	}
	perUnit := float64(defaultNewAPIQuotaPerUnit)
	if credential.Usage.Template == TemplateNewAPI || credential.Usage.Template == TemplateNewAPIToken {
		if scale := readQuotaPerUnit(ctx, client, origin); scale > 0 {
			perUnit = scale
		}
	}
	extracted, err := program.extract(primary.body, secondaryBody(secondary), perUnit)
	if err != nil {
		return nil, err
	}
	if extracted.explicitInvalid {
		return nil, fmt.Errorf("custom usage: %s", firstNonEmpty(extracted.invalidMessage, "query failed"))
	}
	if primary.status >= 300 && !extracted.hasNumbers && extracted.planName == "" {
		return nil, fmt.Errorf("custom usage: %s", firstNonEmpty(extracted.invalidMessage, primary.statusText))
	}
	return extracted.quota(time.Now().UTC()), nil
}

type usageVars struct {
	origin, baseURL, apiKey, accessToken, userID string
}

func applyUsagePlaceholders(source string, vars usageVars) string {
	replacer := strings.NewReplacer(
		"{{origin}}", jsEscape(vars.origin),
		"{{baseUrl}}", jsEscape(vars.baseURL),
		"{{apiKey}}", jsEscape(vars.apiKey),
		"{{accessToken}}", jsEscape(vars.accessToken),
		"{{userId}}", jsEscape(vars.userID),
	)
	return replacer.Replace(source)
}

func jsEscape(value string) string {
	quoted := strconv.Quote(value)
	return quoted[1 : len(quoted)-1]
}

func usageSource(query UsageQuery) (string, error) {
	if query.Template == TemplateCustom {
		script := strings.TrimSpace(query.Script)
		if script == "" {
			return "", fmt.Errorf("custom usage script is required")
		}
		return script, nil
	}
	script, ok := builtinScripts[query.Template]
	if !ok {
		return "", fmt.Errorf("unknown usage template %q", query.Template)
	}
	return script, nil
}

type usageRequest struct {
	URL     string
	Method  string
	Headers map[string]string
	Body    string
}

type usageProgram struct {
	vm           *goja.Runtime
	request      usageRequest
	usageRequest *usageRequest
	extractor    goja.Callable
}

const (
	maxUsageResponseBytes = 1 << 20
	usageScriptMaxStack   = 1024
)

// usageScriptTimeout bounds both compile-time evaluation and extractor calls.
// The goja runtime exposes no host objects (no filesystem, process, timers or
// network), so a script can only consume CPU; Interrupt stops even a tight
// infinite loop.
var usageScriptTimeout = 2 * time.Second

func newUsageRuntime() *goja.Runtime {
	vm := goja.New()
	vm.SetMaxCallStackSize(usageScriptMaxStack)
	return vm
}

func (p usageProgram) extract(primary, usage []byte, quotaPerUnit float64) (usageExtraction, error) {
	timer := time.AfterFunc(usageScriptTimeout, func() { p.vm.Interrupt("usage extractor timed out") })
	defer timer.Stop()
	if err := p.vm.Set("quotaPerUnit", quotaPerUnit); err != nil {
		return usageExtraction{}, err
	}
	result, err := p.extractor(goja.Undefined(), p.vm.ToValue(decodeUsageBody(primary)), p.vm.ToValue(decodeUsageBody(usage)))
	if err != nil {
		return usageExtraction{}, fmt.Errorf("custom usage extractor: %w", err)
	}
	if result == nil || goja.IsUndefined(result) || goja.IsNull(result) {
		return usageExtraction{}, fmt.Errorf("custom usage extractor returned nothing")
	}
	exported, _ := result.Export().(map[string]any)
	if exported == nil {
		return usageExtraction{}, fmt.Errorf("custom usage extractor must return an object")
	}
	return readExtraction(exported), nil
}

func compileUsageProgram(source string) (usageProgram, error) {
	vm := newUsageRuntime()
	timer := time.AfterFunc(usageScriptTimeout, func() { vm.Interrupt("usage script timed out") })
	defer timer.Stop()
	value, err := vm.RunString("var __usageSpec = (" + source + "); __usageSpec")
	if err != nil {
		return usageProgram{}, fmt.Errorf("custom usage script: %w", err)
	}
	object := value.ToObject(vm)
	if object == nil {
		return usageProgram{}, fmt.Errorf("custom usage script must return an object")
	}
	request, err := readUsageRequest(object.Get("request"))
	if err != nil {
		return usageProgram{}, err
	}
	var extra *usageRequest
	if usageValue := object.Get("usageRequest"); usageValue != nil && !goja.IsUndefined(usageValue) && !goja.IsNull(usageValue) {
		parsed, err := readUsageRequest(usageValue)
		if err != nil {
			return usageProgram{}, err
		}
		extra = &parsed
	}
	extractor, ok := goja.AssertFunction(object.Get("extractor"))
	if !ok {
		return usageProgram{}, fmt.Errorf("custom usage script requires an extractor function")
	}
	return usageProgram{vm: vm, request: request, usageRequest: extra, extractor: extractor}, nil
}

func readUsageRequest(value goja.Value) (usageRequest, error) {
	if value == nil || goja.IsUndefined(value) || goja.IsNull(value) {
		return usageRequest{}, fmt.Errorf("custom usage script requires a request")
	}
	exported, _ := value.Export().(map[string]any)
	if exported == nil {
		return usageRequest{}, fmt.Errorf("custom usage script request must be an object")
	}
	rawURL, _ := exported["url"].(string)
	rawURL = strings.TrimSpace(rawURL)
	if err := validateUsageURL(rawURL); err != nil {
		return usageRequest{}, err
	}
	method, _ := exported["method"].(string)
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return usageRequest{}, fmt.Errorf("custom usage request method must be GET or POST")
	}
	body, _ := exported["body"].(string)
	headers := map[string]string{}
	switch raw := exported["headers"].(type) {
	case map[string]any:
		for key, item := range raw {
			text, ok := item.(string)
			if !ok || strings.TrimSpace(key) == "" {
				continue
			}
			headers[key] = text
		}
	case map[string]string:
		headers = raw
	}
	return usageRequest{URL: rawURL, Method: method, Headers: headers, Body: body}, nil
}

func validateUsageURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("custom usage request url is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Host == "" {
		return fmt.Errorf("custom usage request url must be an http or https URL")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
	case "http":
		// A saved key travels in the request headers, so cleartext is only
		// acceptable when the request never leaves the host.
		if !isLoopbackHost(parsed.Hostname()) {
			return fmt.Errorf("custom usage request url must use https unless it targets localhost")
		}
	default:
		return fmt.Errorf("custom usage request url must be an http or https URL")
	}
	if parsed.User != nil {
		return fmt.Errorf("custom usage request url must not carry credentials")
	}
	// Reject non-public IP literals early (metadata / RFC1918). Hostname DNS
	// and dial-time rebinding checks run in usageSend so offline template
	// validation does not depend on network resolution.
	host := parsed.Hostname()
	if ip := net.ParseIP(host); ip != nil {
		if err := checkUsageHost(context.Background(), host, usageFetchAllowsPrivateHosts()); err != nil {
			return err
		}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type usageHTTPResult struct {
	status     int
	statusText string
	body       []byte
}

func usageSend(ctx context.Context, client *http.Client, request usageRequest) (usageHTTPResult, error) {
	if err := validateUsageURL(request.URL); err != nil {
		return usageHTTPResult{}, err
	}
	var payload io.Reader
	if request.Body != "" {
		payload = strings.NewReader(request.Body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, request.Method, request.URL, payload)
	if err != nil {
		return usageHTTPResult{}, err
	}
	for key, value := range request.Headers {
		httpReq.Header.Set(key, value)
	}
	if httpReq.Header.Get("Accept") == "" {
		httpReq.Header.Set("Accept", "application/json")
	}
	if request.Body != "" && httpReq.Header.Get("Content-Type") == "" {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	httpReq.Header.Set("User-Agent", UserAgent)
	allowPrivate := usageFetchAllowsPrivateHosts()
	if err := checkUsageHost(ctx, httpReq.URL.Hostname(), allowPrivate); err != nil {
		return usageHTTPResult{}, err
	}
	guarded, cleanup := usageGuardedClient(ctx, client, httpReq, allowPrivate)
	defer cleanup()
	resp, err := guarded.Do(httpReq)
	if err != nil {
		return usageHTTPResult{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxUsageResponseBytes+1))
	if err != nil {
		return usageHTTPResult{}, err
	}
	if len(raw) > maxUsageResponseBytes {
		return usageHTTPResult{}, fmt.Errorf("custom usage response exceeds %d bytes", maxUsageResponseBytes)
	}
	return usageHTTPResult{status: resp.StatusCode, statusText: http.StatusText(resp.StatusCode), body: raw}, nil
}

func readQuotaPerUnit(ctx context.Context, client *http.Client, origin string) float64 {
	got, err := usageSend(ctx, client, usageRequest{URL: origin + "/api/status", Method: http.MethodGet})
	if err != nil || got.status != http.StatusOK {
		return 0
	}
	var envelope struct {
		Data struct {
			QuotaPerUnit float64 `json:"quota_per_unit"`
		} `json:"data"`
	}
	if json.Unmarshal(got.body, &envelope) != nil {
		return 0
	}
	return envelope.Data.QuotaPerUnit
}

func decodeUsageBody(body []byte) any {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil
	}
	var value any
	if json.Unmarshal(trimmed, &value) != nil {
		return map[string]any{"raw": string(trimmed)}
	}
	return value
}

func secondaryBody(result *usageHTTPResult) []byte {
	if result == nil || result.status >= 300 {
		return nil
	}
	return result.body
}

type usageExtraction struct {
	explicitInvalid bool
	invalidMessage  string
	hasNumbers      bool
	hasTotal        bool
	remaining       float64
	used            float64
	total           float64
	planName        string
}

func readExtraction(object map[string]any) usageExtraction {
	out := usageExtraction{}
	if value, ok := object["isValid"].(bool); ok && !value {
		out.explicitInvalid = true
	}
	if text, ok := object["invalidMessage"].(string); ok {
		out.invalidMessage = strings.TrimSpace(text)
	}
	if text, ok := object["planName"].(string); ok {
		out.planName = strings.TrimSpace(text)
	}
	remaining, hasRemaining := floatField(object, "remaining")
	used, hasUsed := floatField(object, "used")
	total, hasTotal := floatField(object, "total")
	out.hasNumbers = hasRemaining || hasUsed || hasTotal
	out.hasTotal = hasTotal
	out.remaining, out.used, out.total = remaining, used, total
	if !hasUsed {
		out.used = 0
	}
	if hasRemaining && hasTotal && out.total < out.remaining {
		out.total = out.remaining
	}
	if hasTotal && !hasRemaining {
		if out.used > out.total {
			out.used = out.total
		}
		out.remaining = out.total - out.used
	}
	return out
}

func (e usageExtraction) quota(now time.Time) *providers.QuotaInfo {
	if e.planName != "" && !e.hasNumbers {
		return &providers.QuotaInfo{
			Unit: "balance", Plan: e.planName, FetchedAt: now.UTC().Format(time.RFC3339), ProviderID: ProviderID,
			Windows: []providers.QuotaWindow{{ID: "balance", Label: e.planName, Unit: "balance"}},
		}
	}
	if !e.hasNumbers {
		return nil
	}
	// A wallet balance is not a used/total quota. Keep the number alone so the
	// card can show it without inventing a percentage.
	if !e.hasTotal {
		exceeded := e.remaining <= 0
		return &providers.QuotaInfo{
			Remaining: e.remaining, Unit: "balance", Exceeded: exceeded,
			Plan: e.planName, FetchedAt: now.UTC().Format(time.RFC3339), ProviderID: ProviderID,
		}
	}
	info := creditInfo(e.used, e.total, e.remaining, false, now)
	info.Unit = "balance"
	info.Plan = e.planName
	return info
}

func floatField(object map[string]any, key string) (float64, bool) {
	value, ok := object[key]
	if !ok || value == nil {
		return 0, false
	}
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}
