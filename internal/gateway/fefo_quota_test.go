package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

type firstDeltaRecorder struct {
	*httptest.ResponseRecorder
	delta chan struct{}
	once  sync.Once
}

func (w *firstDeltaRecorder) Flush() {
	w.ResponseRecorder.Flush()
	if strings.Contains(w.Body.String(), "response.output_text.delta") {
		w.once.Do(func() { close(w.delta) })
	}
}

func TestQuotaInvalidationRunsAfterTerminalResponseNotStreamHeaders(t *testing.T) {
	const poolID, model = "qoder-pool", "paid"
	allowFinish := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(allowFinish) })
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"first"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		<-allowFinish
		_, _ = io.WriteString(w, `data: {"choices":[{"finish_reason":"stop"}]}`+"\n\n"+"data: [DONE]\n\n")
	}))
	defer worker.Close()
	defer unblock()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: poolID, URL: worker.URL, Provider: "qoder", Region: "global", Runtime: "child_process", Models: []string{model}, MaxInFlight: 1})
	ex := executor.NewChatExecutor(pool, "")
	ex.HTTPClient = worker.Client()
	quotaRefresh := make(chan string, 2)
	h := &Handler{Executor: ex, Pool: pool, KeyLimits: &KeyInFlight{}, AfterAccountUse: func(id, routedModel string, aggregateFEFO bool) {
		item, _ := pool.ByID(id)
		if item.InFlight != 0 {
			t.Errorf("quota invalidation happened before releasing the account slot: %+v", item)
		}
		quotaRefresh <- id + ":" + routedModel
	}}
	id := auth.Identity{Kind: auth.KindKey, KeyID: "limited", MaxInFlight: 1}
	const path, input = "/v1/responses", `{"model":"qoder/paid","stream":true,"input":"hello"}`
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(input))
	w := &firstDeltaRecorder{ResponseRecorder: httptest.NewRecorder(), delta: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.HandleResponses(w, req.WithContext(auth.WithIdentity(req.Context(), id)))
	}()
	select {
	case <-w.delta:
	case <-done:
		t.Fatalf("stream stopped before the first delta: %d %s", w.Code, w.Body.String())
	case <-time.After(5 * time.Second):
		t.Fatal("first delta not relayed")
	}
	if extra := callGateway(h.HandleResponses, path, input, id); extra.Code != http.StatusTooManyRequests {
		t.Fatalf("second request while stream was open: %d %s", extra.Code, extra.Body.String())
	}
	select {
	case call := <-quotaRefresh:
		t.Fatalf("quota invalidation before stream finished: %s", call)
	default:
	}
	unblock()
	select {
	case <-done:
		if !strings.Contains(w.Body.String(), "response.completed") {
			t.Fatalf("stream did not finish: %s", w.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not close")
	}
	select {
	case call := <-quotaRefresh:
		if call != poolID+":"+model {
			t.Fatalf("quota invalidation used %s", call)
		}
	default:
		t.Fatal("missing terminal quota invalidation")
	}
	if !h.KeyLimits.acquire(id) {
		t.Fatal("Key slot did not release after stream completed")
	}
	h.KeyLimits.release(id)
}
