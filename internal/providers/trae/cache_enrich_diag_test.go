package trae

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMaskSessionID(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "-"},
		{"short", "***"},
		{"12345678", "***"},
		{"123456789", "1234...6789"},
		{"d3303c3e-0bfa-4edb-9554-0f19a22ed7a0", "d330...d7a0"},
	}
	for _, tc := range cases {
		got := maskSessionID(tc.in)
		if got != tc.want {
			t.Fatalf("maskSessionID(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if tc.in != "" && strings.Contains(got, tc.in) {
			t.Fatalf("maskSessionID(%q) leaked the full id: %q", tc.in, got)
		}
	}
}

func TestParseSessionUsageVariants(t *testing.T) {
	canonicalExtra := `{"input_token":4035,"output_token":11,"cache_read_token":3968,"cache_write_token":12}`
	cases := []struct {
		name        string
		payload     string
		wantOK      bool
		wantRead    int
		wantWrite   int
		wantReason  string
		wantDetail  string
		wantBillIn  int64
		wantBillOut int64
	}{
		{
			name:      "canonical top-level object",
			payload:   `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":` + canonicalExtra + `}}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 12,
		},
		{
			name:      "data wrapper",
			payload:   `{"code":0,"data":{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":` + canonicalExtra + `}}}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 12,
		},
		{
			name:      "result wrapper and camelCase",
			payload:   `{"result":{"userUsageGroupBySession":{"sessionId":"sess-1","extraInfo":{"inputToken":4035,"outputToken":11,"cacheReadToken":3968,"cacheWriteToken":0}}}}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 0,
		},
		{
			name:      "numeric strings",
			payload:   `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":"4035","output_token":"11","cache_read_token":"3968.0","cache_write_token":"12"}}}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 12,
		},
		{
			name:      "extra_info as JSON string",
			payload:   `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":"{\"input_token\":4035,\"output_token\":11,\"cache_read_token\":3968,\"cache_write_token\":12}"}}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 12,
		},
		{
			name:      "extra_info single-element array",
			payload:   `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":[{"input_token":4035,"output_token":11,"cache_read_token":3968}]}}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 0,
		},
		{
			name:      "flat counters without extra_info",
			payload:   `{"user_usage_group_by_session":{"session_id":"sess-1","input_token":4035,"output_token":11,"cache_read_token":3968}}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 0,
		},
		{
			name:      "array selects matching session",
			payload:   `{"user_usage_group_by_session":[{"session_id":"other","extra_info":{"input_token":1,"output_token":1,"cache_read_token":1}},{"session_id":"sess-1","extra_info":{"input_token":4035,"output_token":11,"cache_read_token":3968,"cache_write_token":5}}]}`,
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 5,
		},
		{
			name:       "invalid json",
			payload:    `{"user_usage_group_by_session":`,
			wantReason: cacheEnrichReasonInvalidJSON,
		},
		{
			name:       "root array",
			payload:    `[]`,
			wantReason: cacheEnrichReasonShapeMissing,
			wantDetail: "root",
		},
		{
			name:       "missing session container",
			payload:    `{"foo":1}`,
			wantReason: cacheEnrichReasonShapeMissing,
			wantDetail: "user_usage_group_by_session",
		},
		{
			name:       "missing response session id",
			payload:    `{"user_usage_group_by_session":{"extra_info":` + canonicalExtra + `}}`,
			wantReason: cacheEnrichReasonShapeMissing,
			wantDetail: "session_id",
		},
		{
			name:       "session mismatch",
			payload:    `{"user_usage_group_by_session":{"session_id":"other","extra_info":` + canonicalExtra + `}}`,
			wantReason: cacheEnrichReasonSessionMismatch,
			wantDetail: "different",
		},
		{
			name:       "array session mismatch",
			payload:    `{"user_usage_group_by_session":[{"session_id":"other","extra_info":` + canonicalExtra + `}]}`,
			wantReason: cacheEnrichReasonSessionMismatch,
			wantDetail: "different",
		},
		{
			name:       "array ambiguous match",
			payload:    `{"user_usage_group_by_session":[{"session_id":"sess-1","extra_info":` + canonicalExtra + `},{"session_id":"sess-1","extra_info":` + canonicalExtra + `}]}`,
			wantReason: cacheEnrichReasonShapeMissing,
			wantDetail: "ambiguous_session",
		},
		{
			name:       "invalid extra_info string",
			payload:    `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":"not-json"}}`,
			wantReason: cacheEnrichReasonShapeMissing,
			wantDetail: "extra_info",
		},
		{
			name:       "fractional input token string",
			payload:    `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":"4035.5","output_token":11,"cache_read_token":3968}}}`,
			wantReason: cacheEnrichReasonShapeMissing,
			wantDetail: "input_token",
		},
		{
			name:       "missing cache read token",
			payload:    `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":4035,"output_token":11}}}`,
			wantReason: cacheEnrichReasonShapeMissing,
			wantDetail: "cache_read_token",
		},
		{
			name:        "input token mismatch",
			payload:     `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":4000,"output_token":11,"cache_read_token":3968}}}`,
			wantReason:  cacheEnrichReasonTokenMismatch,
			wantDetail:  "input",
			wantBillIn:  4000,
			wantBillOut: 11,
		},
		{
			name:        "output token mismatch",
			payload:     `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":4035,"output_token":12,"cache_read_token":3968}}}`,
			wantReason:  cacheEnrichReasonTokenMismatch,
			wantDetail:  "output",
			wantBillIn:  4035,
			wantBillOut: 12,
		},
		{
			name:        "both tokens mismatch",
			payload:     `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":4000,"output_token":12,"cache_read_token":3968}}}`,
			wantReason:  cacheEnrichReasonTokenMismatch,
			wantDetail:  "both",
			wantBillIn:  4000,
			wantBillOut: 12,
		},
		{
			name:        "negative cache read",
			payload:     `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":4035,"output_token":11,"cache_read_token":-1}}}`,
			wantReason:  cacheEnrichReasonInvalidValues,
			wantDetail:  "cache_read_token",
			wantBillIn:  4035,
			wantBillOut: 11,
		},
		{
			name:        "cache read over input",
			payload:     `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":4035,"output_token":11,"cache_read_token":4036}}}`,
			wantReason:  cacheEnrichReasonInvalidValues,
			wantDetail:  "cache_read_token",
			wantBillIn:  4035,
			wantBillOut: 11,
		},
		{
			name:        "negative cache write",
			payload:     `{"user_usage_group_by_session":{"session_id":"sess-1","extra_info":{"input_token":4035,"output_token":11,"cache_read_token":3968,"cache_write_token":-1}}}`,
			wantReason:  cacheEnrichReasonInvalidValues,
			wantDetail:  "cache_write_token",
			wantBillIn:  4035,
			wantBillOut: 11,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := parseSessionUsageDetailed([]byte(tc.payload), "sess-1", 4035, 11)
			if result.ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (result=%+v)", result.ok, tc.wantOK, result)
			}
			if tc.wantOK {
				if result.tokens.Read != tc.wantRead || result.tokens.Write != tc.wantWrite {
					t.Fatalf("tokens = %+v, want read=%d write=%d", result.tokens, tc.wantRead, tc.wantWrite)
				}
				return
			}
			if result.reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q (result=%+v)", result.reason, tc.wantReason, result)
			}
			if tc.wantDetail != "" && result.detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", result.detail, tc.wantDetail)
			}
			if tc.wantBillIn != 0 && result.billInput != tc.wantBillIn {
				t.Fatalf("billInput = %d, want %d", result.billInput, tc.wantBillIn)
			}
			if tc.wantBillOut != 0 && result.billOutput != tc.wantBillOut {
				t.Fatalf("billOutput = %d, want %d", result.billOutput, tc.wantBillOut)
			}
		})
	}
}

func newCapturedCacheEnrichDiagnostics(now *time.Time) (*cacheEnrichDiagnostics, *[]string) {
	var lines []string
	diag := &cacheEnrichDiagnostics{
		interval: time.Minute,
		entries:  map[string]cacheEnrichLogEntry{},
		now:      func() time.Time { return *now },
		logf: func(format string, args ...any) {
			lines = append(lines, fmt.Sprintf(format, args...))
		},
		debugCap: 2,
	}
	return diag, &lines
}

func TestCacheEnrichDiagnosticsThrottleAndRedaction(t *testing.T) {
	now := time.Unix(1700000000, 0)
	diag, lines := newCapturedCacheEnrichDiagnostics(&now)
	session := "sess-1234567890"
	rec := cacheEnrichLogRecord{
		reason: cacheEnrichReasonTokenMismatch, detail: "input", sessionID: session,
		ssePrompt: 4035, sseCompletion: 11, billInput: 4000, billOutput: 11,
		attempts: 2, elapsed: 42 * time.Millisecond,
	}

	diag.logOutcome("acc1", rec)
	if len(*lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(*lines))
	}
	line := (*lines)[0]
	for _, want := range []string{
		"trae cache enrich: failed", "account=acc1", "reason=token_mismatch",
		"detail=input", "session=sess...7890", "sse_prompt=4035", "sse_completion=11",
		"bill_input=4000", "bill_output=11", "attempts=2", "elapsed_ms=42",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("log line %q missing %q", line, want)
		}
	}
	if strings.Contains(line, session) {
		t.Fatalf("log line leaked full session id: %q", line)
	}

	// Same account/reason inside the interval is suppressed.
	diag.logOutcome("acc1", rec)
	now = now.Add(30 * time.Second)
	diag.logOutcome("acc1", rec)
	if len(*lines) != 1 {
		t.Fatalf("throttled lines = %d, want 1", len(*lines))
	}
	// Next interval emits the suppressed count.
	now = now.Add(31 * time.Second)
	diag.logOutcome("acc1", rec)
	if len(*lines) != 2 {
		t.Fatalf("lines after interval = %d, want 2", len(*lines))
	}
	if !strings.Contains((*lines)[1], "suppressed=2") {
		t.Fatalf("second line missing suppressed=2: %q", (*lines)[1])
	}

	// Different status codes are distinct failure keys.
	diag.logOutcome("acc1", cacheEnrichLogRecord{reason: cacheEnrichReasonHTTPStatus, status: 401, sessionID: session, attempts: 1})
	diag.logOutcome("acc1", cacheEnrichLogRecord{reason: cacheEnrichReasonHTTPStatus, status: 500, sessionID: session, attempts: 3})
	diag.logOutcome("acc1", cacheEnrichLogRecord{reason: cacheEnrichReasonHTTPStatus, status: 401, sessionID: session, attempts: 1})
	if len(*lines) != 4 {
		t.Fatalf("lines after status cases = %d, want 4", len(*lines))
	}
	if !strings.Contains((*lines)[2], "status=401") || !strings.Contains((*lines)[3], "status=500") {
		t.Fatalf("status lines = %q / %q", (*lines)[2], (*lines)[3])
	}

	// Different accounts are not throttled by another account's failures.
	diag.logOutcome("acc2", rec)
	if len(*lines) != 5 {
		t.Fatalf("lines after second account = %d, want 5", len(*lines))
	}

	// Success lines log cache counts and are low-volume per account.
	okRec := cacheEnrichLogRecord{
		reason: cacheEnrichReasonSuccess, sessionID: session, read: 3968, write: 12,
		attempts: 1, elapsed: 15 * time.Millisecond,
	}
	diag.logOutcome("acc1", okRec)
	if len(*lines) != 6 {
		t.Fatalf("lines after success = %d, want 6", len(*lines))
	}
	successLine := (*lines)[5]
	for _, want := range []string{"trae cache enrich: ok", "account=acc1", "session=sess...7890", "read=3968", "write=12", "attempts=1", "elapsed_ms=15"} {
		if !strings.Contains(successLine, want) {
			t.Fatalf("success line %q missing %q", successLine, want)
		}
	}
	diag.logOutcome("acc1", okRec)
	if len(*lines) != 6 {
		t.Fatalf("success must be throttled: lines=%d", len(*lines))
	}
	now = now.Add(61 * time.Second)
	diag.logOutcome("acc1", okRec)
	if len(*lines) != 7 || !strings.Contains((*lines)[6], "suppressed=1") {
		t.Fatalf("throttled success line = %v", *lines)
	}
}

func TestCacheEnrichDiagnosticsDebugCap(t *testing.T) {
	now := time.Unix(1700000000, 0)
	diag, lines := newCapturedCacheEnrichDiagnostics(&now)
	diag.debug = true
	diag.debugCap = 2
	for i := 0; i < 4; i++ {
		diag.debugSkip("acc1", "cache_present", "sess-debug-1234", 100, 5)
	}
	if len(*lines) != 2 {
		t.Fatalf("debug lines = %d, want capped at 2", len(*lines))
	}
	if !strings.Contains((*lines)[0], "debug") || !strings.Contains((*lines)[0], "skip=cache_present") ||
		!strings.Contains((*lines)[0], "session=sess...1234") {
		t.Fatalf("debug line = %q", (*lines)[0])
	}
	diag.debug = false
	diag.debugSkip("acc1", "cache_present", "sess-debug-1234", 100, 5)
	if len(*lines) != 2 {
		t.Fatalf("debug disabled still logged: %d", len(*lines))
	}

	t.Setenv(cacheEnrichDebugEnv, "1")
	if !newCacheEnrichDiagnostics().debug {
		t.Fatal("CLI2API_TRAE_CACHE_ENRICH_DEBUG=1 must enable debug diagnostics")
	}
}

func TestSessionUsageHeadersMatchReferenceIdentity(t *testing.T) {
	credential := Credential{AccessToken: "at", UID: "u1", MachineID: "m1", DeviceID: "d1"}
	first := http.Header{}
	SetSessionUsageHeaders(first, credential)
	second := http.Header{}
	SetSessionUsageHeaders(second, credential)

	want := map[string]string{
		"Content-Type":       "application/json",
		"Accept":             "application/json",
		"Authorization":      "Cloud-IDE-JWT at",
		"X-Cloudide-Token":   "at",
		"X-Ide-Token":        "at",
		"X-Uid":              "u1",
		"X-App-Id":           AppID,
		"X-App-Version":      "default",
		"X-Ide-Version":      IdeVersion,
		"X-Ide-Version-Code": IdeVersionCode,
		"X-App-Version-Code": IdeVersionCode,
		"X-Ide-Version-Type": "stable",
		"X-Device-Type":      "windows",
		"X-Device-Cpu":       DeviceCPU,
		"X-OS-Version":       OSVersion,
		"X-System-Type":      DeviceOSInfo,
		"X-Device-Brand":     DeviceBrand,
		"X-Machine-Id":       "m1",
		"X-Device-Id":        "d1",
	}
	for key, value := range want {
		if got := first.Get(key); got != value {
			t.Fatalf("%s = %q, want %q", key, got, value)
		}
	}
	if got := first.Get("Request-Traffic-Type"); got != "prod" {
		t.Fatalf("Request-Traffic-Type = %q, want prod", got)
	}
	requestID := first.Get("X-Request-Id")
	if len(requestID) != 36 || strings.Count(requestID, "-") != 4 {
		t.Fatalf("X-Request-Id = %q, want UUID", requestID)
	}
	if second.Get("X-Request-Id") == requestID {
		t.Fatalf("X-Request-Id must be fresh per request: %q", requestID)
	}
}

func TestCacheEnrichDiagnosticsReasonsEndToEnd(t *testing.T) {
	credential := Credential{AccessToken: "at", UID: "u1", Domain: DomainCN}
	cases := []struct {
		name           string
		sessionID      string
		handler        http.HandlerFunc
		wantOK         bool
		wantRead       int
		wantWrite      int
		wantReason     string
		wantLog        []string
		env            string
		attemptTimeout time.Duration
		totalTimeout   time.Duration
	}{
		{
			name:      "success",
			sessionID: "sess-ok-123456",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, cacheTestBillingJSON("sess-ok-123456", 4035, 11, 3968, 12))
			},
			wantOK:    true,
			wantRead:  3968,
			wantWrite: 12,
			wantLog:   []string{"trae cache enrich: ok", "session=sess...3456", "read=3968", "write=12", "attempts=1"},
		},
		{
			name:      "missing session id",
			sessionID: "",
			handler: func(w http.ResponseWriter, r *http.Request) {
				t.Fatal("missing session id must not call billing")
			},
			wantReason: cacheEnrichReasonMissingSession,
			wantLog:    []string{"reason=missing_session_id", "attempts=0"},
		},
		{
			name:      "disabled by env",
			sessionID: "sess-disabled",
			env:       "0",
			handler: func(w http.ResponseWriter, r *http.Request) {
				t.Fatal("disabled enrichment must not call billing")
			},
			wantReason: cacheEnrichReasonDisabled,
			wantLog:    []string{"reason=disabled", "attempts=0"},
		},
		{
			name:      "http auth failure",
			sessionID: "sess-auth-123456",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"unauthorized"}`)
			},
			wantReason: cacheEnrichReasonHTTPStatus,
			wantLog:    []string{"reason=http_status", "status=401", "attempts=1"},
		},
		{
			name:      "token mismatch logs counts",
			sessionID: "sess-token-123456",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, cacheTestBillingJSON("sess-token-123456", 4000, 11, 3968, 0))
			},
			wantReason: cacheEnrichReasonTokenMismatch,
			wantLog:    []string{"reason=token_mismatch", "detail=input", "sse_prompt=4035", "sse_completion=11", "bill_input=4000", "bill_output=11", "attempts=3"},
		},
		{
			name:      "response too large",
			sessionID: "sess-large-123456",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, strings.Repeat("x", maxSessionUsageBodyBytes+10))
			},
			wantReason: cacheEnrichReasonResponseTooBig,
			wantLog:    []string{"reason=response_too_large", "bytes=65537", "attempts=1"},
		},
		{
			name:           "timeout",
			totalTimeout:   120 * time.Millisecond,
			attemptTimeout: 30 * time.Millisecond,
			sessionID:      "sess-timeout-123456",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case <-r.Context().Done():
				case <-time.After(250 * time.Millisecond):
				}
			},
			wantReason: cacheEnrichReasonTimeout,
			wantLog:    []string{"reason=timeout"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv(cacheEnrichDisableEnv, tc.env)
			}
			client, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != pathSessionUsage {
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
				tc.handler(w, r)
			}))
			client.cacheEnrichTotalTimeout = 900 * time.Millisecond
			client.cacheEnrichAttemptTimeout = 400 * time.Millisecond
			if tc.totalTimeout > 0 {
				client.cacheEnrichTotalTimeout = tc.totalTimeout
			}
			if tc.attemptTimeout > 0 {
				client.cacheEnrichAttemptTimeout = tc.attemptTimeout
			}
			client.cacheEnrichRetryDelays = []time.Duration{time.Millisecond}

			now := time.Unix(1700000000, 0)
			diag, lines := newCapturedCacheEnrichDiagnostics(&now)
			enricher := client.newSessionUsageEnricher(context.Background(), client.http, credential, "acc1")
			enricher.diag = diag

			tokens, ok := enricher.enrich(tc.sessionID, 4035, 11)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (lines=%v)", ok, tc.wantOK, *lines)
			}
			if tc.wantOK && (tokens.Read != tc.wantRead || tokens.Write != tc.wantWrite) {
				t.Fatalf("tokens = %+v, want read=%d write=%d", tokens, tc.wantRead, tc.wantWrite)
			}
			if len(*lines) != 1 {
				t.Fatalf("log lines = %d, want 1: %v", len(*lines), *lines)
			}
			line := (*lines)[0]
			if tc.wantReason != "" && !strings.Contains(line, "reason="+tc.wantReason) {
				t.Fatalf("log line %q missing reason=%s", line, tc.wantReason)
			}
			for _, want := range tc.wantLog {
				if !strings.Contains(line, want) {
					t.Fatalf("log line %q missing %q", line, want)
				}
			}
			if tc.sessionID != "" && strings.Contains(line, tc.sessionID) {
				t.Fatalf("log line leaked full session id: %q", line)
			}
		})
	}
}
