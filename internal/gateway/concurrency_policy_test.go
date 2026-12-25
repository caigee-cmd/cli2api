package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/core/admission"
	"github.com/caigee-cmd/cli2api/internal/executor"
)

func postChatWithIdentity(t *testing.T, handler *Handler, model, keyID string) int {
	t.Helper()
	body := bytes.NewBufferString(fmt.Sprintf(
		`{"model":%q,"stream":false,"messages":[{"role":"user","content":"hi"}]}`, model))
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithIdentity(req.Context(), auth.Identity{
		Kind: auth.KindKey, KeyID: keyID,
	}))
	rec := httptest.NewRecorder()
	handler.HandleChatCompletions(rec, req)
	return rec.Code
}

func newConcurrencyHandler(t *testing.T, accounts []executor.Item) (*Handler, *atomic.Int32, func()) {
	t.Helper()
	var reached atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		time.Sleep(20 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "mock",
			"choices": []any{map[string]any{
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
		})
	}))
	controller, err := admission.New(admission.DefaultConfig(), nil)
	if err != nil {
		upstream.Close()
		t.Fatalf("admission.New: %v", err)
	}
	pool := executor.NewPool(nil, nil)
	for _, item := range accounts {
		item.URL = upstream.URL
		item.Runtime = "child_process"
		pool.Upsert(item)
	}
	exec := executor.NewChatExecutor(pool, "")
	exec.HTTPClient = upstream.Client()
	exec.Admission = controller
	handler := &Handler{Executor: exec, Pool: pool, Admission: controller}
	return handler, &reached, upstream.Close
}

// TestDefaultAdmissionDoesNotRejectProviderOrKeyConcurrency guards the
// product contract that the only configurable request concurrency cap is the
// account MaxInFlight. The old global/API-key/provider caps must not reject a
// burst of healthy requests that the selected account can serve.
func TestDefaultAdmissionDoesNotRejectProviderOrKeyConcurrency(t *testing.T) {
	const requests = 64

	handler, reached, closeAll := newConcurrencyHandler(t, []executor.Item{{
		ID: "acct", Provider: "qoder", Region: "global", MaxInFlight: requests,
	}})
	defer closeAll()

	statuses := make(chan int, requests)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			statuses <- postChatWithIdentity(t, handler, "qoder/mock",
				"key-"+string(rune('a'+index%26))+"-"+string(rune('a'+(index/26)%26)))
		}(i)
	}
	close(start)
	wg.Wait()
	close(statuses)

	var ok, rejected int
	for status := range statuses {
		switch status {
		case http.StatusOK:
			ok++
		case http.StatusTooManyRequests:
			rejected++
		default:
			t.Errorf("unexpected status %d", status)
		}
	}
	if ok != requests || rejected != 0 {
		t.Fatalf("statuses: ok=%d rejected=%d reached=%d; want all %d requests admitted by account capacity",
			ok, rejected, reached.Load(), requests)
	}
}

func TestDefaultAdmissionDoesNotRejectSameAPIKeyBurst(t *testing.T) {
	const requests = 24
	handler, reached, closeAll := newConcurrencyHandler(t, []executor.Item{{
		ID: "acct", Provider: "qoder", Region: "global", MaxInFlight: requests,
	}})
	defer closeAll()

	statuses := make(chan int, requests)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < requests; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			statuses <- postChatWithIdentity(t, handler, "qoder/mock", "one-key")
		}()
	}
	close(start)
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("same-key burst status=%d, want 200; reached=%d", status, reached.Load())
		}
	}
	if reached.Load() != requests {
		t.Fatalf("reached=%d, want %d", reached.Load(), requests)
	}
}

func TestDefaultAdmissionDoesNotRejectGlobalBurst(t *testing.T) {
	providers := []string{"qoder", "workbuddy", "trae", "devin", "command"}
	const perProvider = 30
	items := make([]executor.Item, 0, len(providers))
	for _, provider := range providers {
		items = append(items, executor.Item{
			ID: provider + "-acct", Provider: provider, Region: "global",
			MaxInFlight: perProvider,
		})
	}
	handler, reached, closeAll := newConcurrencyHandler(t, items)
	defer closeAll()

	total := len(providers) * perProvider
	statuses := make(chan int, total)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for p, provider := range providers {
		for i := 0; i < perProvider; i++ {
			wg.Add(1)
			go func(provider string, index int) {
				defer wg.Done()
				<-start
				statuses <- postChatWithIdentity(t, handler, provider+"/mock",
					fmt.Sprintf("key-%d-%d", p, index))
			}(provider, i)
		}
	}
	close(start)
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("global burst status=%d, want 200; reached=%d", status, reached.Load())
		}
	}
	if reached.Load() != int32(total) {
		t.Fatalf("reached=%d, want %d", reached.Load(), total)
	}
}

func TestAccountMaxInFlightConstrainsSchedulingWithoutLocalRateLimit(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var active, maxActive, reached atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := active.Add(1)
		defer active.Add(-1)
		for {
			old := maxActive.Load()
			if now <= old || maxActive.CompareAndSwap(old, now) {
				break
			}
		}
		reached.Add(1)
		once.Do(func() { close(started) })
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "mock",
			"choices": []any{map[string]any{
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			}},
		})
	}))
	defer upstream.Close()

	controller, err := admission.New(admission.DefaultConfig(), nil)
	if err != nil {
		t.Fatalf("admission.New: %v", err)
	}
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{
		ID: "acct", URL: upstream.URL, Provider: "qoder", Region: "global",
		Runtime: "child_process", MaxInFlight: 1,
	})
	exec := executor.NewChatExecutor(pool, "")
	exec.HTTPClient = upstream.Client()
	exec.Admission = controller
	handler := &Handler{Executor: exec, Pool: pool, Admission: controller}
	post := func(keyID string) int { return postChatWithIdentity(t, handler, "qoder/mock", keyID) }

	firstDone := make(chan int, 1)
	go func() { firstDone <- post("key-a") }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not reach upstream")
	}
	secondDone := make(chan int, 1)
	go func() { secondDone <- post("key-b") }()
	select {
	case got := <-secondDone:
		t.Fatalf("second request returned status %d while account slot was busy; want it to wait without a local rate-limit response", got)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	if got := <-firstDone; got != http.StatusOK {
		t.Fatalf("first request status=%d, want 200", got)
	}
	if got := <-secondDone; got != http.StatusOK {
		t.Fatalf("queued request after account slot release status=%d, want 200", got)
	}
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("max concurrent upstream requests on MaxInFlight=1 account = %d, want 1", got)
	}
	if got := reached.Load(); got != 2 {
		t.Fatalf("upstream requests = %d, want 2", got)
	}
}
