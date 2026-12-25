package admission_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/admission"
)

func TestBodyBudgetExactLimitAndOverLimit(t *testing.T) {
	b, err := admission.NewBodyBudget(nil, 8)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	reader := b.Wrap(context.Background(), bytes.NewReader([]byte("12345678")))
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("exact-limit read: %v", err)
	}
	if string(data) != "12345678" {
		t.Fatalf("data = %q", data)
	}
	if got := b.Reserved(); got != 8 {
		t.Fatalf("Reserved = %d, want 8", got)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := b.Reserved(); got != 0 {
		t.Fatalf("Reserved after Close = %d, want 0", got)
	}

	over, err := admission.NewBodyBudget(nil, 8)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	overReader := over.Wrap(context.Background(), bytes.NewReader([]byte("123456789")))
	data, err = io.ReadAll(overReader)
	if !errors.Is(err, admission.ErrBodyBudgetExhausted) {
		t.Fatalf("over-limit error = %v, want ErrBodyBudgetExhausted", err)
	}
	if string(data) != "12345678" {
		t.Fatalf("over-limit prefix = %q", data)
	}
	_ = overReader.Close()
}

func TestBodyBudgetChargesSharedMemoryProgressively(t *testing.T) {
	shared, err := admission.NewMemoryBudget(16)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	b, err := admission.NewBodyBudget(shared, 0)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	b.SetChunkSize(4)
	reader := b.Wrap(context.Background(), bytes.NewReader([]byte("abcdefgh")))
	buf := make([]byte, 4)
	n, err := reader.Read(buf)
	if err != nil || n != 4 {
		t.Fatalf("first read = %d, %v", n, err)
	}
	if got := shared.Used(); got != 4 {
		t.Fatalf("shared Used after first chunk = %d, want 4", got)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("rest read: %v", err)
	}
	if string(append(buf, rest...)) != "abcdefgh" {
		t.Fatalf("data = %q", append(buf, rest...))
	}
	if got := shared.Used(); got != 8 {
		t.Fatalf("shared Used after body = %d, want 8", got)
	}
	_ = reader.Close()
	if got := shared.Used(); got != 0 {
		t.Fatalf("shared Used after Close = %d, want 0", got)
	}
}

func TestBodyBudgetHonorsCanceledContext(t *testing.T) {
	shared, err := admission.NewMemoryBudget(4)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	hold, err := shared.TryReserveBytes(4)
	if err != nil {
		t.Fatalf("hold shared budget: %v", err)
	}
	defer hold()

	b, err := admission.NewBodyBudget(shared, 0)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	b.SetChunkSize(4)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := b.Wrap(ctx, bytes.NewReader([]byte("abcd")))
	buf := make([]byte, 4)
	if _, err := reader.Read(buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("read error = %v, want context.Canceled", err)
	}
	_ = reader.Close()
	if got := b.Reserved(); got != 0 {
		t.Fatalf("Reserved after canceled read = %d, want 0", got)
	}
}

func TestAdmissionAPIKeyLimitOverride(t *testing.T) {
	c := mustNew(t, admission.Config{APIKeyMaxInFlight: 1}, nil)
	override := 2
	r1, err := c.TryAcquire(admission.AcquireRequest{APIKeyID: "k", APIKeyLimitSet: true, APIKeyLimit: override})
	if err != nil {
		t.Fatalf("first override acquire: %v", err)
	}
	r2, err := c.TryAcquire(admission.AcquireRequest{APIKeyID: "k", APIKeyLimitSet: true, APIKeyLimit: override})
	if err != nil {
		t.Fatalf("second override acquire: %v", err)
	}
	if _, err := c.TryAcquire(admission.AcquireRequest{APIKeyID: "k", APIKeyLimitSet: true, APIKeyLimit: override}); !errors.Is(err, admission.ErrRateLimited) {
		t.Fatalf("third override acquire error = %v, want ErrRateLimited", err)
	}
	r1()
	r2()

	// An explicit non-positive override disables the per-key layer for this request.
	unlimited, err := c.TryAcquire(admission.AcquireRequest{APIKeyID: "k", APIKeyLimitSet: true, APIKeyLimit: 0})
	if err != nil {
		t.Fatalf("unlimited override acquire: %v", err)
	}
	unlimited()
}

func TestBodyBudgetAnalysisReservationIsTargetNotAdditive(t *testing.T) {
	shared, err := admission.NewMemoryBudget(64)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	budget, err := admission.NewBodyBudget(shared, 64)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	reader := budget.Wrap(context.Background(), bytes.NewReader([]byte("abcdefgh")))
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != "abcdefgh" {
		t.Fatalf("read = %q, %v", data, err)
	}
	if err := budget.ReserveAnalysisBytes(context.Background(), int64(len(data))); err != nil {
		t.Fatalf("ReserveAnalysisBytes(same): %v", err)
	}
	if got := shared.Used(); got != 8 {
		t.Fatalf("shared Used after idempotent analysis charge = %d, want 8", got)
	}
	if err := budget.ReserveAnalysisBytes(context.Background(), 32); err != nil {
		t.Fatalf("ReserveAnalysisBytes(grow): %v", err)
	}
	if got := shared.Used(); got != 32 {
		t.Fatalf("shared Used after analysis growth = %d, want 32", got)
	}
	if err := budget.ReserveAnalysisBytes(context.Background(), 16); err != nil {
		t.Fatalf("ReserveAnalysisBytes(smaller): %v", err)
	}
	if got := budget.Reserved(); got != 32 {
		t.Fatalf("Reserved must not shrink: %d", got)
	}
	if err := budget.ReserveAnalysisBytes(context.Background(), 65); !errors.Is(err, admission.ErrBodyBudgetExhausted) {
		t.Fatalf("analysis over limit error = %v", err)
	}
	if got := shared.Used(); got != 32 {
		t.Fatalf("shared Used after failed analysis = %d, want 32", got)
	}
	if err := budget.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := shared.Used(); got != 0 {
		t.Fatalf("shared Used after Close = %d", got)
	}
}

func TestBodyBudgetConcurrentAnalysisReservations(t *testing.T) {
	shared, err := admission.NewMemoryBudget(256)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	budget, err := admission.NewBodyBudget(shared, 64)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		size := int64(8 + (i%7)*8)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := budget.ReserveAnalysisBytes(context.Background(), size); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent analysis reservation: %v", err)
	}
	if got := budget.Reserved(); got != 56 {
		t.Fatalf("Reserved after concurrent targets = %d, want 56", got)
	}
	budget.Release()
	if got := shared.Used(); got != 0 {
		t.Fatalf("shared Used after Release = %d", got)
	}
}

func TestBodyBudgetDoesNotConsumeSourceWhenSharedBudgetUnavailable(t *testing.T) {
	shared, err := admission.NewMemoryBudget(4)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	hold, err := shared.TryReserveBytes(4)
	if err != nil {
		t.Fatalf("hold shared budget: %v", err)
	}
	defer hold()
	budget, err := admission.NewBodyBudget(shared, 0)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	budget.SetChunkSize(4)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := budget.Wrap(ctx, bytes.NewReader([]byte("abcd")))
	buf := make([]byte, 4)
	if _, err := reader.Read(buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("read error = %v, want context.Canceled", err)
	}
	if got := budget.Reserved(); got != 0 {
		t.Fatalf("Reserved after failed pre-read reservation = %d", got)
	}
	_ = reader.Close()
}

func TestBodyBudgetSharedBudgetConcurrentBodiesStayWithinLimit(t *testing.T) {
	const sharedLimit = int64(64)
	shared, err := admission.NewMemoryBudget(sharedLimit)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	const bodySize = 31
	budgets := make([]*admission.BodyBudget, 2)
	for i := range budgets {
		budgets[i], err = admission.NewBodyBudget(shared, 1024)
		if err != nil {
			t.Fatalf("NewBodyBudget: %v", err)
		}
	}
	readDone := make(chan struct{})
	read := make(chan struct{}, len(budgets))
	var wg sync.WaitGroup
	errCh := make(chan error, len(budgets))
	for _, budget := range budgets {
		budget := budget
		wg.Add(1)
		go func() {
			defer wg.Done()
			reader := budget.Wrap(context.Background(), bytes.NewReader(bytes.Repeat([]byte("x"), bodySize)))
			data := make([]byte, bodySize)
			_, readErr := io.ReadFull(reader, data)
			if readErr != nil {
				errCh <- readErr
				return
			}
			if len(data) != bodySize {
				errCh <- errors.New("short body read")
				return
			}
			read <- struct{}{}
			<-readDone
			if _, readErr := io.ReadAll(reader); readErr != nil {
				errCh <- readErr
				return
			}
			_ = reader.Close()
		}()
	}
	<-read
	<-read
	if got := shared.Used(); got != 2*bodySize {
		t.Fatalf("shared Used with both bodies live = %d, want %d", got, 2*bodySize)
	}
	close(readDone)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent body read: %v", err)
	}
	if got := shared.Used(); got != 0 {
		t.Fatalf("shared Used after all bodies closed = %d, want 0", got)
	}
}

func TestBodyBudgetSharedBudgetExhaustionDoesNotReadSource(t *testing.T) {
	shared, err := admission.NewMemoryBudget(4)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	hold, err := shared.TryReserveBytes(4)
	if err != nil {
		t.Fatalf("hold shared budget: %v", err)
	}
	defer hold()

	source := &countingReader{r: bytes.NewReader([]byte("abcd"))}
	budget, err := admission.NewBodyBudget(shared, 0)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	reader := budget.Wrap(context.Background(), source)
	buf := make([]byte, 4)
	if _, err := reader.Read(buf); !errors.Is(err, admission.ErrMemoryBudgetExceeded) {
		t.Fatalf("read error = %v, want ErrMemoryBudgetExceeded", err)
	}
	if got := source.reads; got != 0 {
		t.Fatalf("source reads = %d, want 0 when shared budget is unavailable", got)
	}
	if got := budget.Reserved(); got != 0 {
		t.Fatalf("Reserved after failed shared reservation = %d, want 0", got)
	}
	_ = reader.Close()
}

func TestBodyBudgetLargerThanSharedBudgetFailsClosedWithoutDeadlock(t *testing.T) {
	shared, err := admission.NewMemoryBudget(4)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	budget, err := admission.NewBodyBudget(shared, 8)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	reader := budget.Wrap(context.Background(), bytes.NewReader([]byte("12345678")))

	done := make(chan struct{})
	var (
		data    []byte
		readErr error
	)
	go func() {
		defer close(done)
		data, readErr = io.ReadAll(reader)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("body larger than shared budget deadlocked")
	}
	if !errors.Is(readErr, admission.ErrMemoryBudgetExceeded) {
		t.Fatalf("read error = %v, want ErrMemoryBudgetExceeded", readErr)
	}
	if string(data) != "1234" {
		t.Fatalf("prefix = %q, want the 4 authorized bytes", data)
	}
	_ = reader.Close()
	if got := shared.Used(); got != 0 {
		t.Fatalf("shared Used after Close = %d, want 0", got)
	}
}

type countingReader struct {
	r     io.Reader
	reads int
}

func (r *countingReader) Read(p []byte) (int, error) {
	r.reads++
	return r.r.Read(p)
}

func TestBodyBudgetShortReadReleasesUnusedGrowth(t *testing.T) {
	shared, err := admission.NewMemoryBudget(64)
	if err != nil {
		t.Fatalf("NewMemoryBudget: %v", err)
	}
	budget, err := admission.NewBodyBudget(shared, 64)
	if err != nil {
		t.Fatalf("NewBodyBudget: %v", err)
	}
	// One byte is returned from a 512-byte caller buffer. Only the byte the
	// caller actually saw may remain charged; the unused growth is returned so
	// another request can use it immediately.
	reader := budget.Wrap(context.Background(), bytes.NewReader([]byte("x")))
	buf := make([]byte, 512)
	n, err := reader.Read(buf)
	if err != nil || n != 1 {
		t.Fatalf("short read = %d, %v", n, err)
	}
	if got := shared.Used(); got != 1 {
		t.Fatalf("shared Used after short read = %d, want 1", got)
	}
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatalf("remaining read: %v", err)
	}
	if got := shared.Used(); got != 1 {
		t.Fatalf("shared Used after EOF = %d, want 1", got)
	}
	_ = reader.Close()
	if got := shared.Used(); got != 0 {
		t.Fatalf("shared Used after Close = %d, want 0", got)
	}
}
