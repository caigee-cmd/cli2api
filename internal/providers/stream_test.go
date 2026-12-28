package providers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHeadDeadlineSuccessDoesNotCancelBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "body-still-readable")
	}))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	resp, err := DoWithFirstByteTimeout(server.Client(), req, 2*time.Second)
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("body was truncated by the head deadline: %v", err)
	}
	if string(body) != "body-still-readable" {
		t.Fatalf("body=%q", body)
	}
}

func TestHeadDeadlineTimeoutIsFirstByteError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
	}))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	_, err := DoWithFirstByteTimeout(server.Client(), req, 30*time.Millisecond)
	if !errors.Is(err, ErrFirstByteTimeout) {
		t.Fatalf("err=%v, want ErrFirstByteTimeout", err)
	}
}

func TestHeadDeadlineParentCancelStaysCancel(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(parent, http.MethodGet, "http://127.0.0.1:1", nil)
	cancel()
	_, err := DoWithFirstByteTimeout(&http.Client{}, req, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
}

func TestIdleBodyReportsErrStreamIdle(t *testing.T) {
	pr, pw := io.Pipe()
	body := NewIdleBody(pr, 40*time.Millisecond)
	defer body.Close()

	go func() {
		_, _ = io.WriteString(pw, "first")
		time.Sleep(150 * time.Millisecond)
		_ = pw.Close()
	}()

	_, err := io.ReadAll(body)
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("err=%v, want ErrStreamIdle", err)
	}
	if !errors.Is(err, ErrFirstByteTimeout) {
		t.Fatalf("ErrStreamIdle must remain recognizable as an upstream hang: %v", err)
	}
}

func TestIdleBodyResetsOnProgress(t *testing.T) {
	pr, pw := io.Pipe()
	body := NewIdleBody(pr, 40*time.Millisecond)
	defer body.Close()

	go func() {
		for i := 0; i < 6; i++ {
			_, _ = io.WriteString(pw, "x")
			time.Sleep(20 * time.Millisecond)
		}
		_ = pw.Close()
	}()

	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("progressing stream was cut off: %v", err)
	}
	if strings.Count(string(data), "x") != 6 {
		t.Fatalf("data=%q", data)
	}
}

func TestIdleBodyCloseIsIdempotent(t *testing.T) {
	pr, pw := io.Pipe()
	body := NewIdleBody(pr, time.Second)
	if err := body.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := body.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	_ = pw.Close()
}

func TestCollectedBodyStalledStreamFailsIdle(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()

	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	resp = CollectedBody(resp, 50*time.Millisecond)
	started := time.Now()
	_, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !errors.Is(err, ErrStreamIdle) {
		t.Fatalf("err=%v, want ErrStreamIdle", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("stalled collected body took %s; idle guard did not fire", elapsed)
	}
}

func TestCollectedBodyProgressingLongStreamSucceeds(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		for i := 0; i < 6; i++ {
			_, _ = io.WriteString(w, "data: chunk\n\n")
			flusher.Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}))
	defer server.Close()

	resp, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	// Total duration (~120ms) exceeds the 50ms idle timeout, but every gap is
	// below it, so the collected response must complete.
	resp = CollectedBody(resp, 50*time.Millisecond)
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("progressing stream was cut off: %v", err)
	}
	if strings.Count(string(body), "data: chunk") != 6 {
		t.Fatalf("body=%q", body)
	}
}
