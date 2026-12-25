package logs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type blockingPersister struct {
	persistOnly
	entered chan struct{}
	release chan struct{}
}

func (p *blockingPersister) InsertRequestLog(context.Context, accounts.RequestLog) error {
	select {
	case p.entered <- struct{}{}:
	default:
	}
	<-p.release
	return nil
}

func TestRequestRecorderDoesNotBlockStreamCompletionOnSlowStore(t *testing.T) {
	persister := &blockingPersister{entered: make(chan struct{}, 1), release: make(chan struct{})}
	recorder := NewRequestRecorder(persister)
	done := make(chan struct{})
	go func() {
		defer close(done)
		start := time.Now()
		for i := 0; i < 400; i++ {
			recorder.Start(accounts.RequestLog{ID: "req", Status: accounts.RequestStatusStarted})
			recorder.Finish(accounts.RequestLog{ID: "req", Status: accounts.RequestStatusOK})
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("recorder calls blocked on a slow store for %s", elapsed)
		}
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start/Finish blocked while the store writer was stalled")
	}
	close(persister.release)
	recorder.Close()
}

// TestRequestRecorderNeverDropsStartOrTerminal verifies the bounded queue bug:
// hundreds of unique starts and terminal finishes against a stalled store must
// all remain pending and be persisted when the store recovers.
func TestRequestRecorderNeverDropsStartOrTerminal(t *testing.T) {
	persister := &collectingPersister{release: make(chan struct{})}
	recorder := NewRequestRecorder(persister)
	const n = 400
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("req_%03d", i)
		recorder.Start(accounts.RequestLog{ID: id, Status: accounts.RequestStatusStarted})
		recorder.Finish(accounts.RequestLog{ID: id, Status: accounts.RequestStatusOK})
	}
	// Let the worker block on the first store call, then release it.
	close(persister.release)
	recorder.Close()
	if got := persister.startCount(); got != n {
		t.Fatalf("persisted starts = %d, want %d", got, n)
	}
	if got := persister.finishCount(); got != n {
		t.Fatalf("persisted terminals = %d, want %d", got, n)
	}
}

// TestRequestRecorderIgnoresTerminalRegression proves the first terminal
// finish is the only terminal write. A late streaming update must not make the
// row look open again.
func TestRequestRecorderIgnoresTerminalRegression(t *testing.T) {
	persister := &collectingPersister{release: make(chan struct{})}
	recorder := NewRequestRecorder(persister)
	recorder.Start(accounts.RequestLog{ID: "r1", Status: accounts.RequestStatusStarted})
	recorder.Finish(accounts.RequestLog{ID: "r1", Status: accounts.RequestStatusOK})
	recorder.Finish(accounts.RequestLog{ID: "r1", Status: accounts.RequestStatusStreaming})
	close(persister.release)
	recorder.Close()
	if got := persister.finishCount(); got != 1 {
		t.Fatalf("terminal writes = %d, want exactly 1", got)
	}
}
