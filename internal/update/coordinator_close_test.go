package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type blockingReleaseChecker struct {
	started chan struct{}
}

func (b *blockingReleaseChecker) Check(ctx context.Context, _ bool) (Info, error) {
	close(b.started)
	<-ctx.Done()
	return Info{}, ctx.Err()
}

func TestCoordinatorCloseCancelsBackgroundUpdateWork(t *testing.T) {
	checker := &blockingReleaseChecker{started: make(chan struct{})}
	c := &Coordinator{Checker: checker}
	rec := httptest.NewRecorder()
	c.HandlePrepare(rec, httptest.NewRequest(http.MethodPost, "/api/system/update/prepare", nil))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}
	select {
	case <-checker.started:
	case <-time.After(2 * time.Second):
		t.Fatal("background prepare did not start")
	}
	done := make(chan struct{})
	go func() {
		c.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Coordinator.Close did not cancel and wait for background work")
	}
	if c.Running.Load() {
		t.Fatal("Running stayed true after cancelled prepare")
	}
}
