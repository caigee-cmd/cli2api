package gateway

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type streamRouteTestCatalog map[string]accounts.Aggregation

func (c streamRouteTestCatalog) Resolve(_ context.Context, id string, _ map[string]bool) (accounts.Aggregation, error) {
	agg, ok := c[id]
	if !ok {
		return accounts.Aggregation{}, accounts.ErrAggregationNotFound
	}
	return agg, nil
}

func (c streamRouteTestCatalog) Catalog(context.Context) (map[string]accounts.Aggregation, error) {
	return c, nil
}

type streamRouteTestAdapter func(context.Context, string, translate.ChatRequest) (*http.Response, error)

func (f streamRouteTestAdapter) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	return providers.ChatOutcome{}, providers.ErrUnsupported
}

func (f streamRouteTestAdapter) ChatStream(ctx context.Context, id string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	resp, err := f(ctx, id, req)
	return resp, providers.ResolvedChat{}, err
}

func TestOpenAIStreamRouteIdentityWithNamedGroup(t *testing.T) {
	const primaryID, backupID = "synthetic-primary", "synthetic-backup"
	const rootID, tierID = "chat-route", "first-tier"
	const pipeline = `{"version":1,"steps":[
        {"id":"first","kind":"group","aggregation_id":"first-tier"},
        {"id":"second","kind":"member","provider":"workbuddy","region":"cn","model":"backup-model"}]}`

	for _, tc := range []struct {
		name            string
		early, fallback bool
	}{
		{name: "early failover", early: true, fallback: true},
		{name: "fast failover", fallback: true},
		{name: "early terminal failure", early: true},
		{name: "fast terminal failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(heartbeatEnvInterval, "1000")
			if tc.early {
				t.Setenv(heartbeatEnvAfter, "1000")
			} else {
				t.Setenv(heartbeatEnvAfter, "60000")
			}

			// Run the real handler and executor with a named priority group
			// that tries its account before a separate fallback provider.
			pool := executor.NewPool(nil, nil)
			pool.Upsert(executor.Item{ID: primaryID, Provider: "qoder", Region: "global", Runtime: "in_process", Models: []string{"primary-model"}})
			pool.Upsert(executor.Item{ID: backupID, Provider: "workbuddy", Region: "cn", Runtime: "in_process", Models: []string{"backup-model"}})
			catalog := streamRouteTestCatalog{
				rootID: {ID: rootID, Enabled: true, Strategy: accounts.AggregationPriority, AllowFallbacks: tc.fallback, MaxAttempts: 2, Document: pipeline},
				tierID: {ID: tierID, Enabled: true, Strategy: accounts.AggregationPriority, Members: []accounts.AggregationMember{
					{AccountID: primaryID, Provider: "qoder", Region: "global", Model: "primary-model", Weight: 1},
				}},
			}

			primaryStarted := make(chan struct{})
			releasePrimary := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(releasePrimary) })
			if !tc.early {
				unblock()
			}
			var calls []string
			registry := providers.NewRegistry()
			registry.Register(providers.Adapter{ID: "qoder", Chat: streamRouteTestAdapter(func(ctx context.Context, id string, req translate.ChatRequest) (*http.Response, error) {
				calls = append(calls, id+"/"+req.Model)
				close(primaryStarted)
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-releasePrimary:
					return nil, &providers.Error{Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "synthetic primary rate limit"}
				}
			})})
			registry.Register(providers.Adapter{ID: "workbuddy", Chat: streamRouteTestAdapter(func(_ context.Context, id string, req translate.ChatRequest) (*http.Response, error) {
				calls = append(calls, id+"/"+req.Model)
				body := `data: {"choices":[{"index":0,"delta":{"content":"served-by-backup"}}]}` + "\n\ndata: [DONE]\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
			})})
			ex := executor.NewChatExecutor(pool, "")
			ex.Providers = registry
			h := &Handler{Executor: ex, Pool: pool, Aggregations: catalog}
			identity := auth.Identity{Kind: auth.KindKey, KeyID: "synthetic-route-key", ModelAggregation: true, AllowedProviders: []string{accounts.AggregationProvider}}
			handled := make(chan struct{})
			mux := http.NewServeMux()
			mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
				defer close(handled)
				h.HandleChatCompletions(w, r.WithContext(auth.WithIdentity(r.Context(), identity)))
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			defer unblock()
			client := server.Client()
			client.Timeout = 8 * time.Second
			resp, err := client.Post(server.URL+"/v1/chat/completions", "application/json", strings.NewReader(
				`{"model":"chat-route","messages":[{"role":"user","content":"hello"}],"stream":true}`))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			reader := bufio.NewReader(resp.Body)
			if tc.early {
				first, err := reader.ReadString('\n')
				if err != nil || first != ": keepalive\n" {
					t.Fatalf("expected a heartbeat ahead of the blocked upstream, got %q (%v)", first, err)
				}
				select {
				case <-primaryStarted:
				default:
					t.Fatal("the heartbeat must land after selecting the named group primary")
				}
				unblock()
			}
			body, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			<-handled

			wantStatus := http.StatusOK
			wantType, wantAccount, wantProvider := "text/event-stream", "", ""
			wantCalls := []string{primaryID + "/primary-model"}
			if tc.fallback {
				wantCalls = append(wantCalls, backupID+"/backup-model")
				if !strings.Contains(string(body), "served-by-backup") || !strings.Contains(string(body), "data: [DONE]") {
					t.Fatalf("did not relay the backup answer and terminal event: %s", body)
				}
				if !tc.early {
					wantAccount, wantProvider = backupID, "workbuddy"
				}
			} else {
				if !tc.early {
					wantStatus = http.StatusTooManyRequests
					wantType = "application/json"
				}
				if !strings.Contains(string(body), `"code":"rate_limit_exceeded"`) || strings.Contains(string(body), "[DONE]") {
					t.Fatalf("missing expected terminal rate-limit error: %s", body)
				}
				if tc.early && strings.Count(string(body), `data: {"error":`) != 1 {
					t.Fatalf("want a single error event, got: %s", body)
				}
			}
			if !slices.Equal(calls, wantCalls) {
				t.Fatalf("dispatched %v, want %v", calls, wantCalls)
			}
			if resp.StatusCode != wantStatus || !strings.HasPrefix(resp.Header.Get("Content-Type"), wantType) || resp.Header.Get("X-Request-Id") == "" {
				t.Fatalf("unexpected response: status=%d headers=%v body=%s", resp.StatusCode, resp.Header, body)
			}
			for k, want := range map[string]string{"X-CLI2API-Account": wantAccount, "X-Qoder-Account": wantAccount, "X-CLI2API-Provider": wantProvider} {
				got := resp.Header.Values(k)
				if (want == "" && len(got) != 0) || (want != "" && !slices.Equal(got, []string{want})) {
					t.Errorf("%s = %q, want %q; response body = %s", k, got, want, body)
				}
			}
		})
	}
}
