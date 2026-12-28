package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

// End-to-end guard for the reported incident: a session previously bound to
// the final custom-API seat must not keep escaping there once the earlier
// WorkBuddy/Trae/CodeArts seats are healthy. The first turn is overridden by
// canvas priority (sticky_escape + priority_preempted), the successful turn
// rebinds the session to the first seat, and the next turn stays there.
func TestAggregatePriorityStickyPinDoesNotEscapeToLaterSeat(t *testing.T) {
	var wbHits, trHits, caHits, cuHits atomic.Int32
	mkServer := func(hits *atomic.Int32, content string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"deepseek-v4.1-flash","choices":[{"message":{"content":"`+content+`"},"finish_reason":"stop"}],"usage":{"source":"upstream"}}`)
		}))
	}
	wb := mkServer(&wbHits, "wb")
	defer wb.Close()
	tr := mkServer(&trHits, "tr")
	defer tr.Close()
	ca := mkServer(&caHits, "ca")
	defer ca.Close()
	cu := mkServer(&cuHits, "cu")
	defer cu.Close()

	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "wb1", URL: wb.URL, Provider: "workbuddy", Region: "cn", Runtime: "child_process", Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(Item{ID: "wb2", URL: wb.URL, Provider: "workbuddy", Region: "cn", Runtime: "child_process", Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(Item{ID: "tr1", URL: tr.URL, Provider: "trae", Region: "cn", Runtime: "child_process", Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(Item{ID: "ca1", URL: ca.URL, Provider: "codearts", Region: "cn", Runtime: "child_process", Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(Item{ID: "cu1", URL: cu.URL, Provider: "custom", Region: "global", Runtime: "child_process", Models: []string{"deepseek-v4.1-flash"}})
	pool.Upsert(Item{ID: "cu2", URL: cu.URL, Provider: "custom", Region: "global", Runtime: "child_process", Models: []string{"deepseek-v4.1-flash"}})

	plan := NewAggregatePlan(accounts.Aggregation{
		ID:             "deepseek-v4.1-flash",
		Strategy:       accounts.AggregationPriority,
		AllowFallbacks: true,
		MaxAttempts:    0,
		Members: []accounts.AggregationMember{
			{Provider: "workbuddy", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 0},
			{Provider: "trae", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 1},
			{Provider: "codearts", Region: "cn", Model: "deepseek-v4.1-flash", Priority: 2},
			{Provider: "custom", Region: "global", Model: "deepseek-v4.1-flash", AccountID: "cu1", Priority: 3},
			{Provider: "custom", Region: "global", Model: "deepseek-v4.1-flash", AccountID: "cu2", Priority: 4},
		},
	})

	ex := NewChatExecutor(pool, "")
	// The per-model "ordered" strategy only takes effect when the global
	// strategy-override switch is on (the same switch the console surfaces).
	ex.Pool.SetAggregationStrategyOverride(true)
	ex.SessionAffinity.Bind("prio-session", "cu1")
	ctx := WithAggregatePlan(WithSessionKey(context.Background(), "prio-session"), plan)
	req := translate.ChatRequest{
		Model:    "deepseek-v4.1-flash",
		Messages: []translate.ChatMessage{{Role: "user", Content: "hi"}},
	}

	first, err := ex.ChatNonStream(ctx, req, "", "")
	if err != nil {
		t.Fatalf("first turn: %v", err)
	}
	if first.AccountID != "wb1" && first.AccountID != "wb2" {
		t.Fatalf("first turn account=%q, want a B1 workbuddy account; sticky cu1 must not escape", first.AccountID)
	}
	if first.Routing != routingStickyEscape {
		t.Fatalf("first turn routing=%q, want %q", first.Routing, routingStickyEscape)
	}
	if reason := ex.SessionAffinity.Stats().LastEscapeReason; reason != "priority_preempted" {
		t.Fatalf("escape reason=%q, want priority_preempted", reason)
	}
	if cuHits.Load() != 0 {
		t.Fatalf("custom-API seat received %d requests while earlier seats were healthy", cuHits.Load())
	}
	if wbHits.Load() == 0 {
		t.Fatal("B1 workbuddy seat should have served the first turn")
	}

	// The successful turn rebinds the session to the account that actually
	// served it; the next turn must stay on that first seat as a normal sticky.
	second, err := ex.ChatNonStream(ctx, req, "", "")
	if err != nil {
		t.Fatalf("second turn: %v", err)
	}
	if second.AccountID != first.AccountID {
		t.Fatalf("second turn account=%q, want rebound B1 account %q", second.AccountID, first.AccountID)
	}
	if second.Routing != routingSticky {
		t.Fatalf("second turn routing=%q, want %q after rebind", second.Routing, routingSticky)
	}
	if cuHits.Load() != 0 {
		t.Fatalf("custom-API seat received %d requests across both turns", cuHits.Load())
	}
}
