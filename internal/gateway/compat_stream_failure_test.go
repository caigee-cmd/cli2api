package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestCompatibilityStreamFailureUsesAttemptedModelForBothResponseModes(t *testing.T) {
	for _, test := range []struct {
		name            string
		nativeResponses bool
	}{
		{name: "compatibility"},
		{name: "native responses", nativeResponses: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := executor.NewPool(nil, nil)
			pool.Upsert(executor.Item{
				ID: "account-a", Provider: "workbuddy", Region: "cn",
				Models: []string{"real-a"},
			})
			ex := executor.NewChatExecutor(pool, "")
			h := &Handler{Executor: ex, Pool: pool}
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/responses", nil)
			execution := Execution{Request: translate.ChatRequest{Model: "public-logical-model"}}
			upstream := executor.StreamResult{
				AccountID: "account-a", PoolAccountID: "account-a", AttemptedModel: "real-a",
				NativeResponses: test.nativeResponses,
			}

			h.observeCompatibilityStreamFailure(req, execution, upstream, &providers.Error{
				Kind: accounts.KindRateLimit, Status: http.StatusTooManyRequests,
				RetryAfter: time.Minute, Message: "late stream failure",
			})

			item, ok := pool.ByID("account-a")
			if !ok {
				t.Fatal("account missing from pool")
			}
			if _, ok := item.ModelDownUntil["real-a"]; !ok {
				t.Fatalf("attempted provider model was not cooled: %+v", item.ModelDownUntil)
			}
			if _, ok := item.ModelDownUntil["public-logical-model"]; ok {
				t.Fatalf("logical aggregate model must not be cooled: %+v", item.ModelDownUntil)
			}
		})
	}
}
