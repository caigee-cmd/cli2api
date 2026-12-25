package logs

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

type persistOnly struct{}

func (persistOnly) InsertRequestLog(context.Context, accounts.RequestLog) error {
	return nil
}
func (persistOnly) UpdateRequestLog(context.Context, accounts.RequestLog) error {
	return nil
}
func (persistOnly) InsertRequestAttempt(context.Context, accounts.RequestAttempt) error {
	return nil
}
func (persistOnly) InsertRequestStreamDiagnostic(context.Context, accounts.RequestStreamDiagnostic) error {
	return nil
}
func (persistOnly) InsertRequestUsageDetail(context.Context, accounts.RequestUsageDetail) error {
	return nil
}
func (persistOnly) PurgeRequestLogs(context.Context, time.Duration, int) (int64, error) {
	return 0, nil
}
func (persistOnly) ExpireRequestLogDetail(context.Context, time.Duration) (int64, error) {
	return 0, nil
}

func TestRequestRecorderStoreRequiresQuerySurface(t *testing.T) {
	recorder := NewRequestRecorder(persistOnly{})
	if recorder.Store() != nil {
		t.Fatal("persist-only recorder should not advertise RequestQuery")
	}
}

type collectingPersister struct {
	persistOnly
	mu       sync.Mutex
	release  chan struct{}
	starts   int
	finishes int
}

func (p *collectingPersister) InsertRequestLog(_ context.Context, log accounts.RequestLog) error {
	<-p.release
	p.mu.Lock()
	p.starts++
	p.mu.Unlock()
	return nil
}

func (p *collectingPersister) UpdateRequestLog(_ context.Context, log accounts.RequestLog) error {
	<-p.release
	p.mu.Lock()
	p.finishes++
	p.mu.Unlock()
	return nil
}

func (p *collectingPersister) startCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.starts
}

func (p *collectingPersister) finishCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.finishes
}
