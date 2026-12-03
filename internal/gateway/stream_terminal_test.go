package gateway

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

const chatStreamText = `data: {"choices":[{"delta":{"content":"hello"}}]}` + "\n\n"
const chatStreamFinish = `data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\n"
const chatStreamUsage = `data: {"usage":{"prompt_tokens":7,"completion_tokens":3}}` + "\n\n"
const chatStreamDone = "data: [DONE]\n\n"

var chatStreamRelays = []struct {
	name, terminal string
	relay          func(*httptest.ResponseRecorder, io.Reader) (StreamRelayStats, error)
}{
	{"openai", chatStreamDone, func(w *httptest.ResponseRecorder, body io.Reader) (StreamRelayStats, error) {
		return RelayOpenAIStream(w, body)
	}},
	{"anthropic", "event: message_stop\n", func(w *httptest.ResponseRecorder, body io.Reader) (StreamRelayStats, error) {
		return RelayAnthropicStream(w, body, "req", "model")
	}},
	{"responses", "event: response.completed\n", func(w *httptest.ResponseRecorder, body io.Reader) (StreamRelayStats, error) {
		return RelayResponsesStream(w, body, "req", "model", nil)
	}},
}

func TestChatStreamRelaysStopAtDone(t *testing.T) {
	for _, tc := range chatStreamRelays {
		t.Run(tc.name, func(t *testing.T) {
			tail := &unexpectedEOFReader{}
			upstream := io.MultiReader(strings.NewReader(chatStreamText+chatStreamFinish+chatStreamUsage+chatStreamDone), tail)
			w := httptest.NewRecorder()
			stats, err := tc.relay(w, upstream)
			if err != nil || tail.read || !stats.SawDone || strings.Count(w.Body.String(), tc.terminal) != 1 {
				t.Fatalf("err=%v readTail=%t done=%t body=%s", err, tail.read, stats.SawDone, w.Body.String())
			}
			if derefInt(stats.PromptTokens) != 7 || derefInt(stats.CompletionTokens) != 3 {
				t.Fatalf("usage before [DONE] was not preserved: %+v", stats)
			}
		})
	}
}

func TestChatStreamRelaysKeepMissingDoneBehavior(t *testing.T) {
	for _, tc := range chatStreamRelays {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			stats, err := tc.relay(w, strings.NewReader(chatStreamText+chatStreamFinish))
			if tc.name == "openai" {
				if err != nil || !stats.SawDone || strings.Count(w.Body.String(), tc.terminal) != 1 {
					t.Fatalf("raw relay should synthesize [DONE]: err=%v done=%t body=%s", err, stats.SawDone, w.Body.String())
				}
			} else if err == nil || ClassifyAPIError(err).Code != "upstream_stream_incomplete" || stats.SawDone || strings.Contains(w.Body.String(), tc.terminal) {
				t.Fatalf("compatibility relay must require [DONE]: err=%v done=%t body=%s", err, stats.SawDone, w.Body.String())
			}
		})
	}
}

func TestChatStreamRelaysStopAtUpstreamError(t *testing.T) {
	for _, tc := range chatStreamRelays {
		t.Run(tc.name, func(t *testing.T) {
			const upstreamError = "event: error\n" + `data: {"error":{"code":"rate_limit_exceeded","message":"slow down"}}` + "\n\n"
			tail := &unexpectedEOFReader{}
			upstream := io.MultiReader(strings.NewReader(chatStreamText+upstreamError), tail)
			w := httptest.NewRecorder()
			stats, err := tc.relay(w, upstream)
			if err == nil || ClassifyAPIError(err).Kind != accounts.KindRateLimit || tail.read || stats.SawDone {
				t.Fatalf("want original rate limit without reading past it: err=%v readTail=%t done=%t body=%s", err, tail.read, stats.SawDone, w.Body.String())
			}
			if tc.name == "openai" && strings.Count(w.Body.String(), "rate_limit_exceeded") != 1 {
				t.Fatalf("raw relay should write the upstream failure once: %s", w.Body.String())
			}
			if strings.Contains(w.Body.String(), tc.terminal) {
				t.Fatalf("relay emitted a success frame after failure: %s", w.Body.String())
			}
		})
	}
}

type rejectDoneWriter struct{ *httptest.ResponseRecorder }

func (w rejectDoneWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "[DONE]") {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

func TestOpenAIStreamDoesNotMarkUnwrittenDone(t *testing.T) {
	w := rejectDoneWriter{httptest.NewRecorder()}
	tail := &unexpectedEOFReader{}
	stats, err := RelayOpenAIStream(w, io.MultiReader(strings.NewReader(chatStreamText+chatStreamDone), tail))
	if !IsStreamClientDisconnect(err) || stats.SawDone || tail.read {
		t.Fatalf("want a write failure without a terminal marker: err=%v done=%t readTail=%t", err, stats.SawDone, tail.read)
	}
	if stats.DownstreamTerminal != "error" || stats.FlushState != "error" {
		t.Fatalf("downstream terminal not recorded: %+v", stats)
	}
}

type rejectTerminalWriter struct {
	*httptest.ResponseRecorder
	marker string
}

func (w rejectTerminalWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.marker) {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(p)
}

func TestCompatibilityRelaysDoNotMarkUnwrittenTerminal(t *testing.T) {
	cases := []struct {
		name, marker string
		relay        func(io.Writer, io.Reader) (StreamRelayStats, error)
	}{
		{"anthropic", "event: message_stop\n", func(w io.Writer, body io.Reader) (StreamRelayStats, error) {
			return RelayAnthropicStream(w, body, "req", "model")
		}},
		{"responses", "event: response.completed\n", func(w io.Writer, body io.Reader) (StreamRelayStats, error) {
			return RelayResponsesStream(w, body, "req", "model", nil)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := &rejectTerminalWriter{ResponseRecorder: httptest.NewRecorder(), marker: tc.marker}
			ups := strings.NewReader(chatStreamText + chatStreamFinish + chatStreamUsage + chatStreamDone)
			stats, err := tc.relay(w, ups)
			if err == nil || !IsStreamClientDisconnect(err) {
				t.Fatalf("terminal write failure not propagated: err=%v", err)
			}
			if stats.DownstreamDone || stats.DownstreamTerminal != "error" || stats.FlushState != "error" {
				t.Fatalf("relay marked an unwritten terminal as delivered: %+v", stats)
			}
		})
	}
}
