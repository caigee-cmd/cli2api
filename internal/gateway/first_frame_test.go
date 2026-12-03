package gateway

import (
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/executor"
)

type stagedReadCloser struct {
	mu     sync.Mutex
	stages [][]byte
	closed chan struct{}
	once   sync.Once
}

func (b *stagedReadCloser) Read(p []byte) (int, error) {
	b.mu.Lock()
	if len(b.stages) > 0 {
		chunk := b.stages[0]
		b.stages = b.stages[1:]
		b.mu.Unlock()
		copy(p, chunk)
		return len(chunk), nil
	}
	b.mu.Unlock()
	<-b.closed
	return 0, io.ErrClosedPipe
}

func (b *stagedReadCloser) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestFirstFrameGuardTimesOutOnHeartbeatsOnly(t *testing.T) {
	t.Setenv("CLI2API_STREAM_FIRST_FRAME_TIMEOUT_MS", "30")
	body := &stagedReadCloser{
		stages: [][]byte{[]byte(": keepalive\n\n")},
		closed: make(chan struct{}),
	}
	guarded, stop := guardFirstFrame(body)
	defer stop()
	if _, err := guarded.Read(make([]byte, 64)); err != nil {
		t.Fatalf("comment read: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := guarded.Read(make([]byte, 64))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, executor.ErrStreamFirstFrameTimeout) {
			t.Fatalf("err = %v, want first-frame timeout", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("guard did not close a heartbeat-only body")
	}
}

func TestFirstFrameGuardStopsOnValidDataFrame(t *testing.T) {
	t.Setenv("CLI2API_STREAM_FIRST_FRAME_TIMEOUT_MS", "30")
	body := &stagedReadCloser{
		stages: [][]byte{[]byte("data: {\"choices\":[]}\n\n"), []byte("data: [DONE]\n\n")},
		closed: make(chan struct{}),
	}
	guarded, stop := guardFirstFrame(body)
	defer stop()
	if _, err := guarded.Read(make([]byte, 128)); err != nil {
		t.Fatalf("data read: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	select {
	case <-body.closed:
		t.Fatal("valid data frame did not stop the first-frame timer")
	default:
	}
	if _, err := guarded.Read(make([]byte, 128)); err != nil {
		t.Fatalf("second read after timer window: %v", err)
	}
}
