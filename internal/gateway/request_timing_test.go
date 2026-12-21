package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	applogs "github.com/caigee-cmd/cli2api/internal/logs"
)

type timingGatewayStore struct {
	*recordingRequestStore
	attempts []accounts.RequestAttempt
}

func (s *timingGatewayStore) InsertRequestAttempt(_ context.Context, attempt accounts.RequestAttempt) error {
	s.mu.Lock()
	s.attempts = append(s.attempts, attempt)
	s.mu.Unlock()
	return nil
}

func TestChatRequestLogsGatewayTiming(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-timed","model":"qoder/mock","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer upstream.Close()

	requestStore := &timingGatewayStore{recordingRequestStore: &recordingRequestStore{}}
	recorder := applogs.NewRequestRecorder(requestStore)
	defer recorder.Close()
	handler, closeAll := newHeartbeatFollowupHandler(t, upstream.URL, recorder)
	defer closeAll()
	gateway := httptest.NewServer(handler)
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(
		`{"model":"qoder/mock","stream":false,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		requestStore.mu.Lock()
		var started *accounts.RequestLog
		for i := range requestStore.updates {
			if requestStore.updates[i].Status == accounts.RequestStatusStarted {
				started = &requestStore.updates[i]
			}
		}
		var upstreamMs *int
		for i := range requestStore.attempts {
			if requestStore.attempts[i].UpstreamStartMs != nil {
				upstreamMs = requestStore.attempts[i].UpstreamStartMs
				break
			}
		}
		requestStore.mu.Unlock()
		if started != nil && started.ParseMs != nil && upstreamMs != nil {
			if *started.ParseMs < 0 || *upstreamMs < *started.ParseMs {
				t.Fatalf("invalid timing: parse=%d upstream=%d", *started.ParseMs, *upstreamMs)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	requestStore.mu.Lock()
	t.Fatalf("request log did not receive timing: updates=%+v attempts=%+v", requestStore.updates, requestStore.attempts)
	requestStore.mu.Unlock()
}
