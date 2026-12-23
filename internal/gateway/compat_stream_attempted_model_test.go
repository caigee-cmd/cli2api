package gateway

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/executor"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestObserveCompatibilityStreamFailureUsesAttemptedModel(t *testing.T) {
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{
		ID: "account-a", Provider: "qoder", Region: "global", Runtime: string(providers.RuntimeInProcess),
		Models: []string{"real-a", "public-logical-model"},
	})
	chat := executor.NewChatExecutor(pool, "")
	h := &Handler{Executor: chat, Pool: pool}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	h.observeCompatibilityStreamFailure(req, Execution{
		Request: translate.ChatRequest{Model: "public-logical-model"},
	}, executor.StreamResult{
		PoolAccountID: "account-a", AttemptedModel: "real-a",
	}, errors.New("late upstream stream failure"))

	item, ok := pool.ByID("account-a")
	if !ok {
		t.Fatal("account missing from pool")
	}
	if item.ModelUpstreamDownUntil["real-a"].IsZero() {
		t.Fatalf("attempted provider model was not cooled: %+v", item.ModelUpstreamDownUntil)
	}
	if !item.ModelUpstreamDownUntil["public-logical-model"].IsZero() {
		t.Fatalf("logical aggregate model was incorrectly cooled: %+v", item.ModelUpstreamDownUntil)
	}
}
