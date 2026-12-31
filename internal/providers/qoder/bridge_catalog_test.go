package qoder

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestBridgeCatalogWaiterHonorsCancellation(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var signalStart sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		signalStart.Do(func() { close(started) })
		select {
		case <-release:
			_, _ = io.WriteString(w, `{"chat":[{"key":"test-model"}]}`)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	releaseServer := sync.OnceFunc(func() { close(release) })
	defer releaseServer()
	bridge := newTestBridge(t, "fake-pat-secret-0123456789abcdef")
	region := *bridge.Region
	region.ChatBase = server.URL
	bridge.Region = &region

	leaderDone := make(chan error, 1)
	go func() {
		_, err := bridge.CatalogModels(t.Context())
		leaderDone <- err
	}()
	select {
	case <-started:
	case err := <-leaderDone:
		t.Fatalf("catalog lookup returned before reaching the server: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("catalog lookup did not reach the server")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	waiterDone := make(chan error, 1)
	go func() {
		_, err := bridge.CatalogModels(ctx)
		waiterDone <- err
	}()
	select {
	case err := <-waiterDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting for catalog returned %v, want deadline exceeded", err)
		}
	case <-time.After(time.Second):
		t.Fatal("catalog lookup ignored the waiter's deadline")
	}
	releaseServer()
	select {
	case err := <-leaderDone:
		if err != nil {
			t.Fatalf("shared catalog lookup failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shared catalog lookup did not finish")
	}
}

func TestBridgeCatalogSharesFailureAfterInitiatorCancels(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstreamErr := errors.New("catalog temporarily unavailable")
		release := make(chan struct{})
		var fetches int
		bridge := &Bridge{catalogFetch: func(ctx context.Context) ([]map[string]any, error) {
			fetches++
			select {
			case <-release:
				return nil, upstreamErr
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}}
		waitForCatalog := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)
			go func() {
				_, err := bridge.CatalogModels(ctx)
				done <- err
			}()
			return done
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		initiator := waitForCatalog(ctx)
		synctest.Wait()
		first := waitForCatalog(t.Context())
		second := waitForCatalog(t.Context())
		synctest.Wait()
		cancel()
		if err := <-initiator; !errors.Is(err, context.Canceled) {
			t.Fatalf("initiator returned %v, want context canceled", err)
		}
		close(release)
		for _, waiter := range []<-chan error{first, second} {
			if err := <-waiter; !errors.Is(err, upstreamErr) {
				t.Fatalf("waiter returned %v, want shared upstream error", err)
			}
		}
		synctest.Wait()
		if fetches != 1 {
			t.Fatalf("%d catalog fetches, want one", fetches)
		}
	})
}

func TestBridgeCatalogPreservesRoutingSnapshotOnEmptyRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fetches int
		bridge := &Bridge{catalogFetch: func(context.Context) ([]map[string]any, error) {
			fetches++
			if fetches == 2 {
				return []map[string]any{}, nil
			}
			return []map[string]any{{"key": "test-model"}}, nil
		}}
		if entries, err := bridge.CatalogModels(t.Context()); err != nil || len(entries) != 1 {
			t.Fatalf("initial catalog = %v, err = %v", entries, err)
		}
		time.Sleep(catalogTTL + time.Second)
		if entries, err := bridge.CatalogModels(t.Context()); err != nil || len(entries) != 0 {
			t.Fatalf("empty refresh = %v, err = %v", entries, err)
		}
		if entries, err := bridge.RoutingCatalog(t.Context()); err != nil || len(entries) != 1 || entries[0]["key"] != "test-model" {
			t.Fatalf("routing catalog after empty refresh = %v, err = %v", entries, err)
		}
		if fetches != 2 {
			t.Fatalf("%d catalog fetches, want two", fetches)
		}
		if entries, err := bridge.CatalogModels(t.Context()); err != nil || len(entries) != 1 || fetches != 3 {
			t.Fatalf("next refresh = %v, err = %v, fetched %d times", entries, err, fetches)
		}
	})
}
