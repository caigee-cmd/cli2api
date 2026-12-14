package executor

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

type guardFakeChat struct {
	noHead     bool
	blockBody  bool
	headDelay  time.Duration
	body       string
	streams    atomic.Int32
	nonStreams atomic.Int32
}

func (f *guardFakeChat) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	f.nonStreams.Add(1)
	if f.noHead {
		<-ctx.Done()
		return providers.ChatOutcome{}, ctx.Err()
	}
	return providers.ChatOutcome{Content: "ok", FinishReason: "stop"}, nil
}

func (f *guardFakeChat) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	f.streams.Add(1)
	if f.noHead || f.headDelay > 0 {
		select {
		case <-ctx.Done():
			return nil, providers.ResolvedChat{}, ctx.Err()
		case <-time.After(f.headDelay):
		}
	}
	if f.noHead {
		<-ctx.Done()
		return nil, providers.ResolvedChat{}, ctx.Err()
	}
	if f.blockBody {
		pr, _ := io.Pipe()
		return &http.Response{
			StatusCode: http.StatusOK, Status: "200 OK",
			Header: http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:   pr,
		}, providers.ResolvedChat{}, nil
	}
	body := f.body
	if body == "" {
		body = "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n"
	}
	return &http.Response{
		StatusCode: http.StatusOK, Status: "200 OK",
		Header: http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:   io.NopCloser(strings.NewReader(body)),
	}, providers.ResolvedChat{}, nil
}

func TestChatStreamFailoverOnHeadTimeout(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "custom", Models: []string{"m"}})
	pool.Upsert(Item{ID: "b", Provider: "custom", Models: []string{"m"}})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Chat: &accountSwitchChat{first: &guardFakeChat{noHead: true}, second: &guardFakeChat{}}})
	e := ChatExecutor{Pool: pool, Providers: registry, StreamFirstByte: 60 * time.Millisecond, StreamIdle: 90 * time.Millisecond}
	result, err := e.ChatStreamProxy(context.Background(), translate.ChatRequest{Model: "m"}, "", "custom")
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if result.AccountID != "b" {
		t.Fatalf("account=%s, want b after head timeout failover", result.AccountID)
	}
	_, _ = io.ReadAll(result.Response.Body)
	_ = result.Response.Body.Close()
}

func TestChatStreamFailoverOnIdleBody(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "custom", Models: []string{"m"}})
	pool.Upsert(Item{ID: "b", Provider: "custom", Models: []string{"m"}})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Chat: &accountSwitchChat{first: &guardFakeChat{blockBody: true}, second: &guardFakeChat{}}})
	e := ChatExecutor{Pool: pool, Providers: registry, StreamFirstByte: 200 * time.Millisecond, StreamIdle: 50 * time.Millisecond}
	result, err := e.ChatStreamProxy(context.Background(), translate.ChatRequest{Model: "m"}, "", "custom")
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if result.AccountID != "b" {
		t.Fatalf("account=%s, want b after idle-body failover", result.AccountID)
	}
	_, _ = io.ReadAll(result.Response.Body)
	_ = result.Response.Body.Close()
}

func TestChatNonStreamFailoverOnAttemptDeadline(t *testing.T) {
	pool := NewPool(nil, nil)
	pool.Upsert(Item{ID: "a", Provider: "custom", Models: []string{"m"}})
	pool.Upsert(Item{ID: "b", Provider: "custom", Models: []string{"m"}})
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "custom", Chat: &accountSwitchChat{first: &guardFakeChat{noHead: true}, second: &guardFakeChat{}}})
	e := ChatExecutor{Pool: pool, Providers: registry, StreamFirstByte: 60 * time.Millisecond, StreamIdle: 90 * time.Millisecond, NonStreamTimeout: 60 * time.Millisecond}
	result, err := e.ChatNonStream(context.Background(), translate.ChatRequest{Model: "m"}, "", "custom")
	if err != nil {
		t.Fatalf("non-stream: %v", err)
	}
	if result.AccountID != "b" {
		t.Fatalf("account=%s, want b after attempt deadline failover", result.AccountID)
	}
}

func TestRequestContextDoneIgnoresAttemptDeadline(t *testing.T) {
	if requestContextDone(context.Background(), context.DeadlineExceeded) {
		t.Fatal("an attempt-local deadline must not look like a client cancellation")
	}

	parent, cancel := context.WithCancel(context.Background())
	cancel()
	if !requestContextDone(parent, fmt.Errorf("wrapped: %w", context.Canceled)) {
		t.Fatal("a real parent cancellation must still be recognized")
	}
}

type accountSwitchChat struct {
	first  providers.ProviderChat
	second providers.ProviderChat
}

func (a *accountSwitchChat) chat(accountID string) providers.ProviderChat {
	if accountID == "a" {
		return a.first
	}
	return a.second
}

func (a *accountSwitchChat) ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (providers.ChatOutcome, error) {
	return a.chat(accountID).ChatNonStream(ctx, accountID, req)
}

func (a *accountSwitchChat) ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return a.chat(accountID).ChatStream(ctx, accountID, req)
}
