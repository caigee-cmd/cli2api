package contract_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/endpoint"
	"github.com/caigee-cmd/cli2api/internal/server"
)

// The contract checks below drive real requests through the assembled HTTP
// handler instead of grepping router source. Route registration, auth scope,
// method handling, and the per-protocol error envelopes are all observable
// behavior that clients depend on.

const (
	contractConsoleKey = "console-secret"
	contractGatewayKey = "gateway-key"
)

type contractKeyLookup struct{}

func (contractKeyLookup) LookupAPIKey(_ context.Context, secret string) (accounts.APIKey, bool, error) {
	if secret == contractGatewayKey {
		return accounts.APIKey{ID: "key-1", Name: "gateway", Enabled: true}, true, nil
	}
	return accounts.APIKey{}, false, nil
}

func newContractServer() *server.Server {
	return server.New(server.Server{Auth: auth.NewVerifier(contractConsoleKey, contractKeyLookup{})})
}

func contractRequest(t *testing.T, s *server.Server, method, target string, headers map[string]string, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func contractJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if contentType := rec.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "application/json") {
		t.Fatalf("content-type = %q, want application/json (body=%s)", contentType, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v (body=%s)", err, rec.Body.String())
	}
	return body
}

func contractErrorObject(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	errObject, ok := body["error"].(map[string]any)
	if !ok {
		t.Fatalf("body has no error object: %v", body)
	}
	if message, ok := errObject["message"].(string); !ok || message == "" {
		t.Fatalf("error.message missing or empty: %v", errObject)
	}
	return errObject
}

func expectOpenAIError(code string) func(*testing.T, *httptest.ResponseRecorder) {
	return func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		errObject := contractErrorObject(t, contractJSON(t, rec))
		if errObject["code"] != code {
			t.Fatalf("error.code = %v, want %q", errObject["code"], code)
		}
		if _, ok := errObject["type"].(string); !ok {
			t.Fatalf("error.type missing: %v", errObject)
		}
	}
}

func expectAnthropicError(errorType string) func(*testing.T, *httptest.ResponseRecorder) {
	return func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		body := contractJSON(t, rec)
		if body["type"] != "error" {
			t.Fatalf("top-level type = %v, want \"error\"", body["type"])
		}
		errObject := contractErrorObject(t, body)
		if errObject["type"] != errorType {
			t.Fatalf("error.type = %v, want %q", errObject["type"], errorType)
		}
	}
}

func expectGoogleError(status int, googleStatus, reason string) func(*testing.T, *httptest.ResponseRecorder) {
	return func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		errObject := contractErrorObject(t, contractJSON(t, rec))
		if code, ok := errObject["code"].(float64); !ok || int(code) != status {
			t.Fatalf("error.code = %v, want %d", errObject["code"], status)
		}
		if errObject["status"] != googleStatus {
			t.Fatalf("error.status = %v, want %q", errObject["status"], googleStatus)
		}
		details, ok := errObject["details"].([]any)
		if !ok || len(details) == 0 {
			t.Fatalf("error.details missing: %v", errObject)
		}
		first, ok := details[0].(map[string]any)
		if !ok || first["reason"] != reason {
			t.Fatalf("error.details[0].reason = %v, want %q", details[0], reason)
		}
	}
}

func TestGatewayRoutesRejectMissingCredentialsWithProtocolEnvelopes(t *testing.T) {
	s := newContractServer()
	cases := []struct {
		name   string
		method string
		path   string
		check  func(*testing.T, *httptest.ResponseRecorder)
	}{
		{"models", http.MethodGet, endpoint.ModelsPath, expectOpenAIError("invalid_api_key")},
		{"chat", http.MethodPost, endpoint.ChatCompletionsPath, expectOpenAIError("invalid_api_key")},
		{"messages", http.MethodPost, endpoint.MessagesPath, expectAnthropicError("authentication_error")},
		{"responses", http.MethodPost, endpoint.ResponsesPath, expectOpenAIError("invalid_api_key")},
		{"embeddings", http.MethodPost, endpoint.EmbeddingsPath, expectOpenAIError("invalid_api_key")},
		{"gemini models", http.MethodGet, endpoint.GeminiModelsPath, expectGoogleError(http.StatusUnauthorized, "UNAUTHENTICATED", "invalid_api_key")},
		{"gemini generate", http.MethodPost, endpoint.GeminiGenerateContentRoute("gemini-2.5-pro", false), expectGoogleError(http.StatusUnauthorized, "UNAUTHENTICATED", "invalid_api_key")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := contractRequest(t, s, tc.method, tc.path, nil, "")
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("X-CLI2API-Error-Source"); got != "gateway" {
				t.Fatalf("error source header = %q, want gateway", got)
			}
			tc.check(t, rec)
		})
	}
}

func TestGatewayRouteRegistrationMethodsAndUnknownPaths(t *testing.T) {
	s := newContractServer()
	gatewayAuth := map[string]string{"Authorization": "Bearer " + contractGatewayKey}

	rec := contractRequest(t, s, http.MethodGet, endpoint.ModelsPath, gatewayAuth, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("models status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	body := contractJSON(t, rec)
	if body["object"] != "list" {
		t.Fatalf("models object = %v, want list", body["object"])
	}
	if _, ok := body["data"]; !ok {
		t.Fatalf("models response has no data member: %v", body)
	}

	methodCases := []struct {
		name    string
		method  string
		path    string
		allow   string
		check   func(*testing.T, *httptest.ResponseRecorder)
		hasBody bool
	}{
		{name: "models", method: http.MethodPost, path: endpoint.ModelsPath, allow: "GET", check: expectOpenAIError("method_not_allowed"), hasBody: true},
		{name: "chat", method: http.MethodGet, path: endpoint.ChatCompletionsPath, allow: "POST", check: expectOpenAIError("method_not_allowed")},
		{name: "messages", method: http.MethodGet, path: endpoint.MessagesPath, allow: "POST", check: expectAnthropicError("invalid_request_error")},
		{name: "responses", method: http.MethodGet, path: endpoint.ResponsesPath, allow: "POST", check: expectOpenAIError("method_not_allowed")},
		{name: "embeddings", method: http.MethodGet, path: endpoint.EmbeddingsPath, allow: "POST", check: expectOpenAIError("method_not_allowed")},
	}
	for _, tc := range methodCases {
		t.Run("method "+tc.name, func(t *testing.T) {
			payload := ""
			if tc.hasBody {
				payload = "{}"
			}
			rec := contractRequest(t, s, tc.method, tc.path, gatewayAuth, payload)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d, want 405 (body=%s)", rec.Code, rec.Body.String())
			}
			if allow := rec.Header().Get("Allow"); !strings.Contains(allow, tc.allow) {
				t.Fatalf("Allow = %q, want it to contain %q", allow, tc.allow)
			}
			tc.check(t, rec)
		})
	}

	t.Run("unknown v1 path stays a JSON envelope", func(t *testing.T) {
		rec := contractRequest(t, s, http.MethodPost, "/v1/not-a-route", gatewayAuth, "{}")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
		}
		expectOpenAIError("unknown_endpoint")(t, rec)
	})

	t.Run("unknown gemini action uses the google envelope", func(t *testing.T) {
		rec := contractRequest(t, s, http.MethodPost, endpoint.GeminiModelsPath+"/gemini-2.5-pro:countTokens", gatewayAuth, "{}")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body=%s)", rec.Code, rec.Body.String())
		}
		expectGoogleError(http.StatusNotFound, "NOT_FOUND", "unknown_endpoint")(t, rec)
	})

	t.Run("preflight", func(t *testing.T) {
		rec := contractRequest(t, s, http.MethodOptions, endpoint.ChatCompletionsPath, map[string]string{
			"Origin":                        "https://example.com",
			"Access-Control-Request-Method": http.MethodPost,
		}, "")
		if rec.Code != http.StatusNoContent {
			t.Fatalf("preflight status = %d, want 204", rec.Code)
		}
		if rec.Header().Get("Access-Control-Allow-Origin") == "" {
			t.Fatal("preflight did not advertise Access-Control-Allow-Origin")
		}
	})
}

func TestConsoleRoutesVersionedLegacyAndKeyScope(t *testing.T) {
	s := newContractServer()
	consoleAuth := map[string]string{"Authorization": "Bearer " + contractConsoleKey}
	gatewayAuth := map[string]string{"Authorization": "Bearer " + contractGatewayKey}

	for _, path := range []string{"/api/v1/logs/stats", "/api/logs/stats"} {
		t.Run("reachable "+path, func(t *testing.T) {
			rec := contractRequest(t, s, http.MethodGet, path, consoleAuth, "")
			if rec.Code == http.StatusNotFound {
				t.Fatalf("%s is not registered (body=%s)", path, rec.Body.String())
			}
			if got := rec.Header().Get(endpoint.ConsoleAPIVersionHeader); got != endpoint.ConsoleAPIVersion {
				t.Fatalf("version header = %q, want %q", got, endpoint.ConsoleAPIVersion)
			}
			// The contract server has no recorder wired, so the handler must
			// answer with its own service error rather than a route miss.
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503 (body=%s)", rec.Code, rec.Body.String())
			}
			expectOpenAIError("logs_unavailable")(t, rec)
		})
	}

	t.Run("future version is rejected", func(t *testing.T) {
		rec := contractRequest(t, s, http.MethodGet, "/api/v2/logs/stats", consoleAuth, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
		}
		expectOpenAIError("unsupported_api_version")(t, rec)
	})

	t.Run("gateway key cannot reach console routes", func(t *testing.T) {
		rec := contractRequest(t, s, http.MethodGet, "/api/logs/stats", gatewayAuth, "")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
		}
		expectOpenAIError("console_key_required")(t, rec)
	})

	t.Run("query credentials never authenticate console routes", func(t *testing.T) {
		rec := contractRequest(t, s, http.MethodGet, "/api/logs/stats?key="+contractConsoleKey, nil, "")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401 (body=%s)", rec.Code, rec.Body.String())
		}
		expectOpenAIError("invalid_api_key")(t, rec)
	})

	t.Run("query credentials authenticate gateway routes", func(t *testing.T) {
		rec := contractRequest(t, s, http.MethodGet, endpoint.ModelsPath+"?key="+contractGatewayKey, nil, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
		}
	})
}

// TestRequestMetricTotalsExposeSharedCompletionRate pins the JSON members the
// two request-metric endpoints publish. success_rate stays for compatibility;
// completion_rate is the definition both endpoints share.
func TestRequestMetricTotalsExposeSharedCompletionRate(t *testing.T) {
	statsTotals, err := json.Marshal(accounts.RequestStats{})
	if err != nil {
		t.Fatal(err)
	}
	var stats map[string]any
	if err := json.Unmarshal(statsTotals, &stats); err != nil {
		t.Fatal(err)
	}
	statsTotalsObject, ok := stats["totals"].(map[string]any)
	if !ok {
		t.Fatalf("stats has no totals object: %v", stats)
	}
	for _, member := range []string{"requests", "ok", "incomplete", "error", "canceled", "success_rate", "completion_rate"} {
		if _, ok := statsTotalsObject[member]; !ok {
			t.Fatalf("stats totals missing %q: %v", member, statsTotalsObject)
		}
	}

	usageTotals, err := json.Marshal(accounts.RequestUsage{})
	if err != nil {
		t.Fatal(err)
	}
	var usage map[string]any
	if err := json.Unmarshal(usageTotals, &usage); err != nil {
		t.Fatal(err)
	}
	usageTotalsObject, ok := usage["totals"].(map[string]any)
	if !ok {
		t.Fatalf("usage has no totals object: %v", usage)
	}
	for _, member := range []string{"requests", "errors", "ok", "incomplete", "canceled", "success_rate", "completion_rate"} {
		if _, ok := usageTotalsObject[member]; !ok {
			t.Fatalf("usage totals missing %q: %v", member, usageTotalsObject)
		}
	}
}
