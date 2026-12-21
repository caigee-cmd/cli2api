package logs

import (
	"context"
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
