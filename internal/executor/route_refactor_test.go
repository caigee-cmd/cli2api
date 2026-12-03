package executor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestConcurrentDispatchUsesFirstAttemptWhenPreferredSlotIsTaken(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"a"}}]}`)
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Qoder-Account"); got != "b" {
			t.Errorf("worker header=%q, want actual selected account b", got)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"b"}}]}`)
	}))
	defer b.Close()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	p := NewPool([]string{a.URL, b.URL}, []string{"a", "b"})
	for _, id := range []string{"a", "b"} {
		item, _ := p.ByID(id)
		item.MaxInFlight = 1
		p.Upsert(item)
	}
	e := NewChatExecutor(p, "")
	e.MaxAttempts = 1
	attempts := make(chan accounts.RequestAttempt, 2)
	e.OnAttempt = func(a accounts.RequestAttempt) { attempts <- a }
	req := translate.ChatRequest{Model: "shared"}
	route := RouteInput{PublicModel: "shared", Prefer: "a", RequestID: "attempt-a"}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	first := make(chan error, 1)
	go func(route RouteInput) { _, err := e.ChatNonStreamPrepared(ctx, req, route); first <- err }(route)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the first request did not take the slot")
	}
	route.RequestID = "attempt-b"
	result, err := e.ChatNonStreamPrepared(ctx, req, route)
	if err != nil || result.PoolAccountID != "b" || result.AttemptCount != 1 {
		t.Fatalf("second dispatch = %+v, %v", result, err)
	}
	select {
	case attempt := <-attempts:
		if attempt.RequestID != "attempt-b" || attempt.AccountID != "b" || attempt.AttemptIndex != 0 {
			t.Fatalf("dispatch attempt = %+v, want first attempt on b", attempt)
		}
	default:
		t.Fatal("second request did not record its single attempt")
	}
	amb, _ := p.ByID("a")
	free, _ := p.ByID("b")
	if amb.InFlight != 1 || free.InFlight != 0 || amb.LastError != "" || len(amb.ModelDownUntil) != 0 {
		t.Fatalf("contention polluted accounts: a=%+v b=%+v", amb, free)
	}
	unblock()
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

func TestStreamCompletionPreservesNewerBindingAndCooldown(t *testing.T) {
	for _, oldFails := range []bool{false, true} {
		name := "old-success"
		if oldFails {
			name = "old-failure"
		}
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"content":"ok"}}]}`+"\n\n")
				if oldFails == (r.Header.Get("X-Request-Id") == "older") {
					_, _ = io.WriteString(w, `data: {"error":{"status":429,"message":"slow down"}}`+"\n\n")
				} else {
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}
			}))
			defer server.Close()
			p := NewPool(nil, nil)
			p.Upsert(Item{ID: "a", URL: server.URL, Provider: "qoder", MaxInFlight: 2, Models: []string{"model"}})
			e := NewChatExecutor(p, "")
			req := translate.ChatRequest{Model: "model", Stream: true}
			route := RouteInput{SessionKey: "shared-session", RouteModel: req.Model, RequestID: "older"}
			older, err := e.ChatStreamProxyPrepared(t.Context(), req, nil, route)
			if err != nil {
				t.Fatal(err)
			}
			defer older.Response.Body.Close()
			route.RequestID = "newer"
			newer, err := e.ChatStreamProxyPrepared(t.Context(), req, nil, route)
			if err != nil || newer.Routing != routingSticky {
				t.Fatalf("newer stream = %+v, err=%v", newer, err)
			}
			defer newer.Response.Body.Close()
			finish := func(result StreamResult) {
				t.Helper()
				body, err := io.ReadAll(result.Response.Body)
				if err != nil {
					t.Fatal(err)
				}
				for _, line := range strings.Split(string(body), "\n") {
					if payload, ok := strings.CutPrefix(line, "data: "); ok && strings.Contains(payload, `"error"`) {
						err = ClassifyUpstreamBody(0, payload)
						break
					}
				}
				e.FinishStream(t.Context(), result, err)
				result.Response.Body.Close()
			}
			finish(newer)
			finish(older)
			account, _ := p.ByID("a")
			if account.ModelDownUntil["model"].IsZero() || account.InFlight != 0 {
				t.Fatalf("parallel completion lost the failure or slot: %+v", account)
			}
			bound, ok := e.SessionAffinity.Peek(route.SessionKey)
			if ok != oldFails || (ok && bound != "a") {
				t.Fatalf("binding=%q, found=%v, newer stream succeeds=%v", bound, ok, oldFails)
			}
		})
	}
}
