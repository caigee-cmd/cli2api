package qoder

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestQueueStateFromNestedPayload(t *testing.T) {
	raw := []byte(`{"data":{"message":"{\"isQueued\":false,\"serviceAvailable\":true,\"queueType\":\"p4\",\"retryAfterSeconds\":3}"}}`)
	state, ok := queueStateFromPayload(raw)
	if !ok || !state.ready() || state.queueType != "p4" || state.retryAfter != 3*time.Second {
		t.Fatalf("state=%+v ok=%v", state, ok)
	}
	if _, ok := queueStateFromPayload([]byte(`{"ok":true}`)); ok {
		t.Fatal("plain object must not look like a queue state")
	}
}

func TestQueueStatusAndFinishShapes(t *testing.T) {
	t.Setenv("QD_QUEUE_PROTOCOL", "1")
	session, err := NewSession(CLIUser{UID: "uid-q", AccessToken: "at"})
	if err != nil {
		t.Fatal(err)
	}
	var gotStatus, gotFinish *http.Request
	var finishBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == queueStatusPath:
			gotStatus = r.Clone(r.Context())
			_, _ = io.WriteString(w, `{"isQueued":false,"serviceAvailable":true,"queueType":"p4","retryAfterSeconds":0}`)
		case strings.HasPrefix(r.URL.Path, "/algo/api/v2/service/ask/finish"):
			gotFinish = r.Clone(r.Context())
			body, _ := io.ReadAll(r.Body)
			finishBody = string(body)
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("path=%s", r.URL.Path)
		}
	}))
	defer server.Close()
	ChatEndpointHook = func(region string) string { return server.URL + "/algo/chat?Encode=1" }
	t.Cleanup(func() { ChatEndpointHook = nil })

	ready := queueWait(context.Background(), server.Client(), session, "cn", "rs-1", "model-a", "req-1", "ses-1", "p4", time.Second)
	if !ready {
		t.Fatal("queue status should report ready")
	}
	if gotStatus == nil || gotStatus.Method != http.MethodGet {
		t.Fatalf("status request=%v", gotStatus)
	}
	if gotStatus.URL.Query().Get("requestSetId") != "rs-1" || gotStatus.URL.Query().Get("modelKey") != "model-a" || gotStatus.URL.Query().Get("queueType") != "p4" {
		t.Fatalf("query=%s", gotStatus.URL.RawQuery)
	}
	if gotStatus.Header.Get("X-Request-Id") != "req-1" || gotStatus.Header.Get("X-Session-Id") != "ses-1" || gotStatus.Header.Get("Content-Type") != "" {
		t.Fatalf("status headers=%v", gotStatus.Header)
	}
	if gotStatus.Header.Get("Cosy-Clienttype") != "10" || gotStatus.Header.Get("Cosy-Version") != "1.2.2-hotfix.2" {
		t.Fatalf("cosy headers type=%q ver=%q", gotStatus.Header.Get("Cosy-Clienttype"), gotStatus.Header.Get("Cosy-Version"))
	}

	if !queueFinish(context.Background(), server.Client(), session, "cn", "model-a", "rs-1", "uid-q", time.Now().Add(-time.Second)) {
		t.Fatal("finish should succeed")
	}
	if gotFinish == nil || gotFinish.Method != http.MethodPost || gotFinish.URL.RawQuery != "Encode=1" {
		t.Fatalf("finish=%v", gotFinish)
	}
	if finishBody == "" || strings.Contains(finishBody, "request_set_id") {
		t.Fatalf("finish body should be encoded, got %q", finishBody)
	}
	if !queueProtocolEnabled() {
		t.Fatal("protocol should be on")
	}
	t.Setenv("QD_QUEUE_PROTOCOL", "0")
	if queueProtocolEnabled() {
		t.Fatal("QD_QUEUE_PROTOCOL=0 must disable the lease")
	}
}

func TestCLIProfileFallback(t *testing.T) {
	t.Setenv("QD_COSY_PROFILE", "cli")
	session, err := NewSession(CLIUser{UID: "uid-cli", AccessToken: "at"})
	if err != nil {
		t.Fatal(err)
	}
	headers, err := session.Sign("body", "https://api2.qoder.sh/algo/chat?Encode=1", time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if headers["Cosy-ClientType"] != "5" || headers["Cosy-Business-Product"] != "cli" ||
		headers["Cosy-Scene"] != "assistant" || headers["Cosy-Data-Policy"] != "agree" ||
		headers["Cosy-Clientip"] == "" {
		t.Fatalf("cli profile headers=%v", headers)
	}
}
