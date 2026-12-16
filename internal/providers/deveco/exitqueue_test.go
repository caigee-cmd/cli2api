package deveco

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

func TestExitQueueBodyIdempotentCloseAndOnce(t *testing.T) {
	calls := int32(0)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/sse/codeGenie/exitSessionQueue") {
			atomic.AddInt32(&calls, 1)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/codeGenie/modelConfig") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\ndata: [DONE]\n")
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)

	resp, _, err := client.ChatStream(context.Background(), "acct", translate.ChatRequest{Model: "GLM-5.3"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	_ = resp.Body.Close() // second close must not trigger a second exit

	deadline := time.Now().Add(time.Second)
	for atomic.LoadInt32(&calls) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("exitSessionQueue calls = %d, want 1", got)
	}
}

// The exit call is bounded: a wedged server must not hold the next turn.
// The per-client timeout is shortened so the test is fast.
func TestExitQueueBoundedWaitWhenServerHangs(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()

	client, _ := newTestClient(t, server)
	client.exitTimeout = 200 * time.Millisecond
	bundle := chatRequestBundle{
		credential: testCredential(),
		model:      "GLM-5.3",
		identity:   turnIdentity{sessionID: "ses_a", chatID: "c", taskID: "msg_a"},
	}
	done := make(chan struct{})
	go func() {
		client.exitSessionQueue(context.Background(), "acct", bundle)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("exitSessionQueue blocked past its bound")
	}
}

func TestExitQueueCarriesTurnHeadersAndModel(t *testing.T) {
	var gotQuery, gotSession, gotChat, gotTask, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/sse/codeGenie/exitSessionQueue") {
			gotQuery = r.URL.Query().Get("modelId")
			gotSession = r.Header.Get("Session-Id")
			gotChat = r.Header.Get("Chat-Id")
			gotTask = r.Header.Get("x-deveco-task")
			gotAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	client, _ := newTestClient(t, server)
	cred := testCredential()
	client.exitSessionQueue(context.Background(), "acct", chatRequestBundle{
		credential: cred,
		model:      "GLM-5.3",
		identity:   turnIdentity{sessionID: "ses_abc", chatID: "chat-id", taskID: "msg_task"},
	})
	if gotQuery != "GLM-5.3" || gotSession != "ses_abc" || gotChat != "chat-id" || gotTask != "msg_task" || gotAuth != "Bearer access-1" {
		t.Fatalf("exit payload = query %q session %q chat %q task %q auth %q", gotQuery, gotSession, gotChat, gotTask, gotAuth)
	}
}
