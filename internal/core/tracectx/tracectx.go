// Package tracectx carries a lightweight W3C Trace Context through one request.
//
// The gateway does not run a full OTel exporter. It still accepts a caller's
// valid traceparent, creates one when absent, echoes X-Trace-Id, and
// propagates a fresh traceparent on every outbound provider call so gateway
// and upstream logs can be correlated by one trace id.
package tracectx

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"net/http"
	"strings"
	"sync/atomic"
)

const (
	traceparentHeader = "traceparent"
	defaultFlags      = "01"
)

type contextKey struct{}

// Trace is the trace identity established for an inbound request.
type Trace struct {
	TraceID string
	SpanID  string
	Flags   string
}

var spanSeq atomic.Uint64

func init() {
	var seed [8]byte
	if _, err := rand.Read(seed[:]); err == nil {
		spanSeq.Store(binary.BigEndian.Uint64(seed[:]))
	}
}

// WithRequest parses an incoming traceparent or starts a new trace. The
// returned context carries the established trace for egress propagation.
func WithRequest(ctx context.Context, traceparent string) (context.Context, Trace) {
	if ctx == nil {
		ctx = context.Background()
	}
	traceID, flags, ok := parseTraceparent(traceparent)
	if !ok {
		traceID = randomHex(16)
		flags = defaultFlags
	}
	tr := Trace{TraceID: traceID, SpanID: randomHex(8), Flags: flags}
	return context.WithValue(ctx, contextKey{}, tr), tr
}

// FromContext returns the trace established by WithRequest, if any.
func FromContext(ctx context.Context) (Trace, bool) {
	if ctx == nil {
		return Trace{}, false
	}
	tr, ok := ctx.Value(contextKey{}).(Trace)
	if !ok || !validTraceID(tr.TraceID) {
		return Trace{}, false
	}
	return tr, true
}

// TraceID returns the trace id in ctx, or "".
func TraceID(ctx context.Context) string {
	tr, ok := FromContext(ctx)
	if !ok {
		return ""
	}
	return tr.TraceID
}

// ChildTraceparent formats a W3C traceparent whose parent-id is a fresh child
// span id under the request's trace.
func ChildTraceparent(ctx context.Context) string {
	tr, ok := FromContext(ctx)
	if !ok {
		return ""
	}
	flags := tr.Flags
	if flags == "" {
		flags = defaultFlags
	}
	return "00-" + tr.TraceID + "-" + nextSpanID() + "-" + flags
}

// InjectHTTP returns a request carrying traceparent when the context has a
// trace and the caller has not already set one. The request is only cloned
// when a header write is needed.
func InjectHTTP(req *http.Request) *http.Request {
	if req == nil || strings.TrimSpace(req.Header.Get(traceparentHeader)) != "" {
		return req
	}
	header := ChildTraceparent(req.Context())
	if header == "" {
		return req
	}
	cloned := req.Clone(req.Context())
	cloned.Header.Set(traceparentHeader, header)
	return cloned
}

func parseTraceparent(raw string) (traceID, flags string, ok bool) {
	parts := strings.Split(strings.TrimSpace(raw), "-")
	if len(parts) != 4 {
		return "", "", false
	}
	version := strings.ToLower(parts[0])
	if len(version) != 2 || !isHex(version) || version == "ff" {
		return "", "", false
	}
	traceID = strings.ToLower(parts[1])
	parentID := strings.ToLower(parts[2])
	flags = strings.ToLower(parts[3])
	if !validTraceID(traceID) || !validSpanID(parentID) || len(flags) != 2 || !isHex(flags) {
		return "", "", false
	}
	return traceID, flags, true
}

func validTraceID(id string) bool {
	return len(id) == 32 && isHex(id) && strings.Trim(id, "0") != ""
}

func validSpanID(id string) bool {
	return len(id) == 16 && isHex(id) && strings.Trim(id, "0") != ""
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand failure is effectively unrecoverable; fall back to the
		// monotonic counter so a trace id is still unique within the process.
		binary.BigEndian.PutUint64(buf[len(buf)-8:], spanSeq.Add(1))
	}
	if strings.Trim(hex.EncodeToString(buf), "0") == "" {
		buf[len(buf)-1] = 1
	}
	return hex.EncodeToString(buf)
}

func nextSpanID() string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], spanSeq.Add(1))
	return hex.EncodeToString(buf[:])
}
