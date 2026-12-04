package executor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

func TestTransportSendStateSeesInnerDialUnderPost(t *testing.T) {
	dial := &url.Error{Op: "Post", URL: "https://example.test", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	if got := transportSendState(dial); got != RequestStateNotSent {
		t.Fatalf("state = %q, want not_sent", got)
	}
	classified := ClassifyError(dial)
	if !classified.Failover {
		t.Fatalf("a proven-not-sent dial must allow failover: %+v", classified)
	}
	if classified.RequestState != RequestStateNotSent {
		t.Fatalf("request state = %q", classified.RequestState)
	}
}

func TestTransportSendStateWriteIsMaybeSent(t *testing.T) {
	write := &url.Error{Op: "Post", URL: "https://example.test", Err: &net.OpError{Op: "write", Net: "tcp", Err: errors.New("broken pipe")}}
	if got := transportSendState(write); got != RequestStateMaybeSent {
		t.Fatalf("state = %q, want maybe_sent", got)
	}
	if classified := ClassifyError(write); classified.Failover {
		t.Fatalf("a partial write must not allow a replay: %+v", classified)
	}
}

func TestFirstByteTimeoutDoesNotFailover(t *testing.T) {
	err := fmt.Errorf("qoder: %w: no response head", providers.ErrFirstByteTimeout)
	classified := ClassifyError(err)
	if classified.RequestState != RequestStateMaybeSent || classified.RequestSent != true {
		t.Fatalf("first-byte state = %+v", classified)
	}
	if classified.Failover {
		t.Fatalf("first-byte timeout must not switch accounts: %+v", classified)
	}
}

func TestTaggedInternalRetriesSurviveClassification(t *testing.T) {
	err := providers.TagInternalRetries(errors.New("read workbuddy stream: unexpected EOF"), 1)
	if got := ClassifyError(err); got.InternalRetries != 1 {
		t.Fatalf("internal retries lost: %+v", got)
	}
}

func TestLiveParentStreamReadTimeoutIsUpstreamNotCanceled(t *testing.T) {
	ctx := context.Background()
	readErr := StreamReadError(context.DeadlineExceeded)
	classified := ClassifyError(readErr)
	if classified.Kind == accounts.KindCanceled {
		t.Fatalf("live parent read timeout was classified as client cancellation: %+v", classified)
	}
	if classified.RequestState != RequestStateSent {
		t.Fatalf("stream body timeout state = %q, want sent", classified.RequestState)
	}
	if dispatchCancellation(ctx, readErr, classified) != nil {
		t.Fatal("live parent must not synthesize cancellation")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if got := dispatchCancellation(canceled, readErr, classified); !errors.Is(got, context.Canceled) {
		t.Fatalf("a canceled parent must win over the read timeout, got %v", got)
	}
}
