package gateway

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"
)

// flushErrorWriter reports failure only through FlushError, the interface
// http.ResponseController knows about. A relay that checks only Write success
// would misreport delivery here.
type flushErrorWriter struct {
	header http.Header
	body   bytes.Buffer
}

func (w *flushErrorWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *flushErrorWriter) WriteHeader(int) {}
func (w *flushErrorWriter) Write(p []byte) (int, error) {
	return w.body.Write(p)
}
func (w *flushErrorWriter) FlushError() error { return errors.New("client flush failed") }

func TestAllStreamRelaysPropagateFlushError(t *testing.T) {
	cases := []struct {
		name string
		run  func(*flushErrorWriter) (StreamRelayStats, error)
	}{
		{
			name: "openai",
			run: func(w *flushErrorWriter) (StreamRelayStats, error) {
				return RelayOpenAIStream(w, strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"))
			},
		},
		{
			name: "anthropic",
			run: func(w *flushErrorWriter) (StreamRelayStats, error) {
				flush, ok := newStreamFlushWriter(w)
				if !ok {
					t.Fatal("flush-error writer was not recognized")
				}
				return RelayAnthropicStream(flush, strings.NewReader("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"), "req", "model")
			},
		},
		{
			name: "responses",
			run: func(w *flushErrorWriter) (StreamRelayStats, error) {
				flush, _ := newStreamFlushWriter(w)
				return RelayResponsesStream(flush, strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"), "req", "model", nil)
			},
		},
		{
			name: "native responses",
			run: func(w *flushErrorWriter) (StreamRelayStats, error) {
				flush, _ := newStreamFlushWriter(w)
				return RelayNativeResponsesStream(flush, strings.NewReader("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n"), nil)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			writer := &flushErrorWriter{}
			stats, err := tc.run(writer)
			var writeErr *StreamRelayWriteError
			if !errors.As(err, &writeErr) {
				t.Fatalf("err = %T %v, want StreamRelayWriteError", err, err)
			}
			if stats.DownstreamDone {
				t.Fatalf("flush failure was recorded as delivered: %+v", stats)
			}
		})
	}
}
