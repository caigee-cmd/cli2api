package gateway

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/auth"
	"github.com/caigee-cmd/cli2api/internal/executor"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
)

// A direct provider request also omits unconfirmed identity after an early
// commit, but the heartbeat still keeps the connection alive for the answer.
func TestHeartbeatKeepsSlowStreamWithoutUnconfirmedIdentity(t *testing.T) {
	allowUpstream := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-allowUpstream:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":null}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	t.Setenv(heartbeatEnvAfter, "1000")
	t.Setenv(heartbeatEnvInterval, "1000")

	handler, closeAll := newHeartbeatFollowupHandler(t, upstream.URL, nil)
	defer closeAll()

	gateway := httptest.NewServer(handler)
	defer gateway.Close()
	allow := sync.OnceFunc(func() { close(allowUpstream) })
	defer allow()

	client := gateway.Client()
	client.Timeout = 8 * time.Second
	resp, err := client.Post(gateway.URL+"/v1/chat/completions", "application/json",
		strings.NewReader(`{"model":"qoder/mock","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status = %d, headers = %v", resp.StatusCode, resp.Header)
	}
	// The upstream has not returned, so the final routed account is not yet
	// known; keep the early heartbeat identity-free to remain correct on retry.
	for _, key := range []string{"X-CLI2API-Account", "X-Qoder-Account", "X-CLI2API-Provider"} {
		if got := resp.Header.Values(key); len(got) != 0 {
			t.Errorf("early heartbeat sent unconfirmed %s header values: %v", key, got)
		}
	}

	reader := bufio.NewReader(resp.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != ": keepalive\n" {
		t.Fatalf("expected a heartbeat before releasing the upstream, got %q (%v)", line, err)
	}
	allow()
	body, err := io.ReadAll(reader)
	if err != nil || !strings.Contains(string(body), `"content":"ok"`) || !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("stream did not complete: %s (%v)", body, err)
	}
}

// A client that hangs up while the heartbeat is running must be recorded as
// canceled, not as a successful stream open.
func TestHeartbeatDisconnectIsNotRecordedAsStreamOpen(t *testing.T) {
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		time.Sleep(2500 * time.Millisecond)
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = w.Write([]byte(`data: {"choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":null}]}` + "\n\n"))
		flusher.Flush()
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		flusher.Flush()
	}))
	defer upstream.Close()

	t.Setenv(heartbeatEnvAfter, "150")
	t.Setenv(heartbeatEnvInterval, "100")

	store := &recordingRequestStore{}
	recorder := applogs.NewRequestRecorder(store)
	defer recorder.Close()

	handler, closeAll := newHeartbeatFollowupHandler(t, upstream.URL, recorder)
	defer closeAll()

	gateway := httptest.NewServer(handler)
	defer gateway.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gateway.URL+"/v1/chat/completions",
		strings.NewReader(`{"model":"qoder/mock","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}

	reader := bufio.NewReader(resp.Body)
	deadline := time.Now().Add(3 * time.Second)
	sawKeepalive := false
	for time.Now().Before(deadline) {
		line, err := reader.ReadString('\n')
		if strings.HasPrefix(line, ": keepalive") {
			sawKeepalive = true
			break
		}
		if err != nil {
			break
		}
	}
	if !sawKeepalive {
		resp.Body.Close()
		cancel()
		t.Fatal("did not see a heartbeat frame before disconnecting")
	}
	cancel()
	_ = resp.Body.Close()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream was never reached")
	}
	// Give the handler time to Adopt and finish the log after the client is gone
	// and the delayed upstream head arrives.
	time.Sleep(3 * time.Second)
	recorder.Close()

	statuses := store.statuses()
	for _, status := range statuses {
		if status == accounts.RequestStatusStreaming {
			t.Fatalf("heartbeat-phase disconnect was recorded as a normal stream open: %v", statuses)
		}
	}
	foundCanceled := false
	for _, status := range statuses {
		if status == accounts.RequestStatusCanceled {
			foundCanceled = true
		}
	}
	if !foundCanceled {
		t.Fatalf("expected a canceled log entry, got %v", statuses)
	}
}

func newHeartbeatFollowupHandler(t *testing.T, upstreamURL string, recorder *applogs.RequestRecorder) (http.Handler, func()) {
	t.Helper()
	pool := executor.NewPool(nil, nil)
	pool.Upsert(executor.Item{ID: "acct", URL: upstreamURL, Provider: "qoder", Region: "global", Runtime: "child_process"})
	exec := executor.NewChatExecutor(pool, "")
	exec.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	handler := &Handler{Executor: exec, Pool: pool, Recorder: recorder}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", handler.HandleChatCompletions)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithIdentity(r.Context(), auth.Identity{Kind: auth.KindKey, KeyID: "test"})
		mux.ServeHTTP(w, r.WithContext(ctx))
	}), func() {}
}

type recordingRequestStore struct {
	mu      sync.Mutex
	updates []accounts.RequestLog
}

func (s *recordingRequestStore) InsertRequestLog(_ context.Context, log accounts.RequestLog) error {
	s.mu.Lock()
	s.updates = append(s.updates, log)
	s.mu.Unlock()
	return nil
}
func (s *recordingRequestStore) UpdateRequestLog(_ context.Context, log accounts.RequestLog) error {
	s.mu.Lock()
	s.updates = append(s.updates, log)
	s.mu.Unlock()
	return nil
}
func (s *recordingRequestStore) InsertRequestAttempt(context.Context, accounts.RequestAttempt) error {
	return nil
}
func (s *recordingRequestStore) InsertRequestStreamDiagnostic(context.Context, accounts.RequestStreamDiagnostic) error {
	return nil
}
func (s *recordingRequestStore) InsertRequestUsageDetail(context.Context, accounts.RequestUsageDetail) error {
	return nil
}
func (s *recordingRequestStore) PurgeRequestLogs(context.Context, time.Duration, int) (int64, error) {
	return 0, nil
}
func (s *recordingRequestStore) ExpireRequestLogDetail(context.Context, time.Duration) (int64, error) {
	return 0, nil
}

func (s *recordingRequestStore) statuses() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.updates))
	for _, log := range s.updates {
		out = append(out, log.Status)
	}
	return out
}
