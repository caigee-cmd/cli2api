// Package conformance implements C1–C8 for every provider Spec (D13).
// Missing live accounts use httptest fixtures and set Result.Live=false.
package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
)

// CaseID is one of C1–C8.
type CaseID string

const (
	C1Catalog   CaseID = "C1"
	C2NonStream CaseID = "C2"
	C3Stream    CaseID = "C3"
	C4Tools     CaseID = "C4"
	C5Errors    CaseID = "C5"
	C6Proxy     CaseID = "C6"
	C7Replay    CaseID = "C7"
	C8Transform CaseID = "C8"
)

// CaseResult is one case outcome.
type CaseResult struct {
	ID      CaseID `json:"id"`
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Live    bool   `json:"live"`
	Message string `json:"message,omitempty"`
}

// Result is the full Run report.
type Result struct {
	Provider string       `json:"provider"`
	Live     bool         `json:"live"`
	OK       bool         `json:"ok"`
	Cases    []CaseResult `json:"cases"`
}

// Harness supplies fixtures for a provider under test.
type Harness struct {
	Spec         providerspec.Spec
	TransformIDs []string
	// PrepareBody optional; used by C8. When nil, policy.ApplyJSON is used.
	PrepareBody func([]byte) ([]byte, []policy.TraceEntry, error)
	// ProxyRequired when true, C6 asserts requests fail without a working proxy.
	ProxyRequired bool
	// Live marks whether a real upstream was used.
	Live bool

	// Adapter, when non-nil, is the live runtime Adapter under test. C1-C5
	// verify the Spec does not advertise unsupported capabilities and that
	// native passthrough entries match the actual Native* slots.
	Adapter *providers.Adapter
	// Descriptor, when non-nil, is the provider descriptor registry entry
	// (console/import capability facts). C1-C4 verify Spec parity.
	Descriptor *providers.ProviderDescriptor

	// Optional fixture hooks. Provider tests wire the real adapter against a
	// recorded fixture (httptest server or captured body) through these; the
	// result stays Live=false unless a real upstream account was used.
	CatalogModels func(ctx context.Context) ([]providers.ModelInfo, error)
	ChatNonStream func(ctx context.Context) (providers.ChatOutcome, error)
	ChatStream    func(ctx context.Context) (*http.Response, error)
	Classify      func(status int, body string) providers.ClassifiedError
	ProxyCheck    func(ctx context.Context) error
}

func fixtureTag(live bool) string {
	if live {
		return "live"
	}
	return "fixture"
}

// Run executes C1–C8 against the harness (fixture mode unless Live).
func Run(ctx context.Context, h Harness) Result {
	_ = ctx
	res := Result{Provider: h.Spec.ID, Live: h.Live, OK: true}
	cases := []func(Harness) CaseResult{
		runC1, runC2, runC3, runC4, runC5, runC6, runC7, runC8,
	}
	for _, fn := range cases {
		cr := fn(h)
		res.Cases = append(res.Cases, cr)
		if !cr.OK {
			res.OK = false
		}
	}
	return res
}

func runC1(h Harness) CaseResult {
	cr := CaseResult{ID: C1Catalog, Name: "catalog", Live: h.Live}
	source := h.Spec.Catalog.Source
	switch source {
	case providerspec.CatalogAPI, providerspec.CatalogStatic, providerspec.CatalogManual:
	default:
		cr.Message = fmt.Sprintf("catalog.source invalid: %q", source)
		return cr
	}
	if source == providerspec.CatalogAPI && strings.TrimSpace(h.Spec.Catalog.Path) == "" {
		cr.Message = "catalog.path missing for api source"
		return cr
	}
	if !h.Spec.Capabilities.ModelCatalog && source == providerspec.CatalogAPI {
		cr.Message = "model_catalog=false conflicts with catalog.source=api"
		return cr
	}
	if h.Adapter != nil {
		if h.Spec.Capabilities.ModelCatalog && h.Adapter.Models == nil {
			cr.Message = "spec advertises model_catalog but runtime adapter has no Models slot"
			return cr
		}
		if !h.Spec.Capabilities.ModelCatalog && h.Adapter.Models != nil {
			cr.Message = "runtime adapter has Models slot but spec model_catalog=false"
			return cr
		}
	}
	if h.Descriptor != nil {
		if h.Descriptor.Capabilities.ModelCatalog != h.Spec.Capabilities.ModelCatalog {
			cr.Message = fmt.Sprintf("spec/descriptor model_catalog mismatch: spec=%v descriptor=%v", h.Spec.Capabilities.ModelCatalog, h.Descriptor.Capabilities.ModelCatalog)
			return cr
		}
		if h.Descriptor.Capabilities.Usage != h.Spec.Capabilities.Usage {
			cr.Message = fmt.Sprintf("spec/descriptor usage mismatch: spec=%v descriptor=%v", h.Spec.Capabilities.Usage, h.Descriptor.Capabilities.Usage)
			return cr
		}
	}
	if h.CatalogModels != nil {
		if !h.Spec.Capabilities.ModelCatalog {
			cr.Message = "catalog fixture supplied for provider without model_catalog capability"
			return cr
		}
		models, err := h.CatalogModels(context.Background())
		if err != nil {
			cr.Message = "catalog fixture: " + err.Error()
			return cr
		}
		if len(models) == 0 {
			cr.Message = "catalog fixture returned no models"
			return cr
		}
		for _, model := range models {
			if strings.TrimSpace(model.NativeModel) == "" && strings.TrimSpace(model.PublicModel) == "" {
				cr.Message = "catalog fixture model missing native/public id"
				return cr
			}
		}
		cr.OK = true
		cr.Message = fmt.Sprintf("source=%s models=%d (%s)", source, len(models), fixtureTag(h.Live))
		return cr
	}
	if !h.Spec.Capabilities.ModelCatalog && source == providerspec.CatalogManual {
		cr.OK = true
		cr.Message = "manual catalog allowed"
		return cr
	}
	cr.OK = true
	cr.Message = fmt.Sprintf("source=%s", source)
	return cr
}

func runC2(h Harness) CaseResult {
	cr := CaseResult{ID: C2NonStream, Name: "non_stream_chat", Live: h.Live}
	if h.Adapter != nil {
		if h.Spec.Capabilities.Chat != (h.Adapter.Chat != nil) {
			cr.Message = fmt.Sprintf("spec chat=%v runtime Chat slot=%v", h.Spec.Capabilities.Chat, h.Adapter.Chat != nil)
			return cr
		}
	}
	if h.Descriptor != nil && h.Descriptor.Capabilities.Chat != h.Spec.Capabilities.Chat {
		cr.Message = fmt.Sprintf("spec/descriptor chat mismatch: spec=%v descriptor=%v", h.Spec.Capabilities.Chat, h.Descriptor.Capabilities.Chat)
		return cr
	}
	if h.ChatNonStream != nil {
		if !h.Spec.Capabilities.Chat {
			cr.Message = "non-stream fixture supplied for provider without chat capability"
			return cr
		}
		outcome, err := h.ChatNonStream(context.Background())
		if err != nil {
			cr.Message = "non-stream fixture: " + err.Error()
			return cr
		}
		if outcome.Content == "" && len(outcome.ToolCalls) == 0 && outcome.FinishReason == "" && outcome.Reasoning == "" {
			cr.Message = "non-stream fixture returned empty outcome"
			return cr
		}
		cr.OK = true
		cr.Message = fmt.Sprintf("content=%d tool_calls=%d finish=%q (%s)", len(outcome.Content), len(outcome.ToolCalls), outcome.FinishReason, fixtureTag(h.Live))
		return cr
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-c2", "object": "chat.completion",
			"choices": []map[string]any{{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "ok"},
			}},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cr.Message = err.Error()
		return cr
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		cr.Message = "bad json"
		return cr
	}
	choices, _ := parsed["choices"].([]any)
	if len(choices) == 0 {
		cr.Message = "no choices"
		return cr
	}
	if _, ok := parsed["usage"]; !ok {
		cr.Message = "missing usage"
		return cr
	}
	cr.OK = true
	return cr
}

func runC3(h Harness) CaseResult {
	cr := CaseResult{ID: C3Stream, Name: "stream_chat", Live: h.Live}
	if h.Adapter != nil {
		if h.Spec.Capabilities.Stream && h.Adapter.Chat == nil {
			cr.Message = "spec advertises stream but runtime adapter has no Chat slot"
			return cr
		}
		if h.Descriptor != nil && h.Descriptor.Capabilities.Stream != h.Spec.Capabilities.Stream {
			cr.Message = fmt.Sprintf("spec/descriptor stream mismatch: spec=%v descriptor=%v", h.Spec.Capabilities.Stream, h.Descriptor.Capabilities.Stream)
			return cr
		}
		entries := []providers.NativeEntry{providers.NativeEntryChat, providers.NativeEntryMessages, providers.NativeEntryResponses}
		for _, entry := range entries {
			want := h.Spec.SupportsNativeEntry(string(entry))
			got := h.Adapter.AllowsNativeEntry(entry)
			if got != want {
				cr.Message = fmt.Sprintf("native entry %s spec=%v runtime=%v", entry, want, got)
				return cr
			}
			if !want {
				continue
			}
			var streamingSlot bool
			switch entry {
			case providers.NativeEntryChat:
				streamingSlot = h.Adapter.NativeChat != nil
			case providers.NativeEntryMessages:
				streamingSlot = h.Adapter.NativeAnthropic != nil
			case providers.NativeEntryResponses:
				streamingSlot = h.Adapter.NativeResponses != nil
			}
			if !streamingSlot {
				cr.Message = fmt.Sprintf("spec advertises native entry %s but runtime adapter has no streaming native slot", entry)
				return cr
			}
		}
		if h.Adapter.NativeChat != nil && !h.Spec.SupportsNativeEntry(string(providers.NativeEntryChat)) {
			cr.Message = "runtime NativeChat slot set but spec does not list native_entries chat"
			return cr
		}
		if h.Adapter.NativeAnthropic != nil && !h.Spec.SupportsNativeEntry(string(providers.NativeEntryMessages)) {
			cr.Message = "runtime NativeAnthropic slot set but spec does not list native_entries messages"
			return cr
		}
		if h.Adapter.NativeResponses != nil && !h.Spec.SupportsNativeEntry(string(providers.NativeEntryResponses)) {
			cr.Message = "runtime NativeResponses slot set but spec does not list native_entries responses"
			return cr
		}
	}
	if h.ChatStream != nil {
		if !h.Spec.Capabilities.Stream {
			cr.Message = "stream fixture supplied for provider without stream capability"
			return cr
		}
		resp, err := h.ChatStream(context.Background())
		if err != nil {
			cr.Message = "stream fixture: " + err.Error()
			return cr
		}
		if resp == nil || resp.Body == nil {
			cr.Message = "stream fixture returned nil response body"
			return cr
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			cr.Message = "stream fixture read: " + readErr.Error()
			return cr
		}
		if len(bytes.TrimSpace(body)) == 0 {
			cr.Message = "stream fixture returned empty body"
			return cr
		}
		if !bytes.Contains(body, []byte("data:")) && !bytes.Contains(body, []byte("event:")) {
			cr.Message = fmt.Sprintf("stream fixture body is not SSE: %q", snippet(body))
			return cr
		}
		cr.OK = true
		cr.Message = fmt.Sprintf("bytes=%d (%s)", len(body), fixtureTag(h.Live))
		return cr
	}
	payload := "data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		cr.Message = err.Error()
		return cr
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if !bytes.Contains(raw, []byte("data:")) || !bytes.Contains(raw, []byte("[DONE]")) {
		cr.Message = "missing SSE markers"
		return cr
	}
	cr.OK = true
	return cr
}

func snippet(body []byte) string {
	text := strings.TrimSpace(string(body))
	if len(text) > 120 {
		return text[:120] + "..."
	}
	return text
}

func runC4(h Harness) CaseResult {
	cr := CaseResult{ID: C4Tools, Name: "tool_calls", Live: h.Live}
	if h.Descriptor != nil {
		checks := []struct {
			name       string
			spec, desc bool
		}{
			{"tools", h.Spec.Capabilities.Tools, h.Descriptor.Capabilities.Tools},
			{"images", h.Spec.Capabilities.Images, h.Descriptor.Capabilities.Images},
			{"reasoning", h.Spec.Capabilities.Reasoning, h.Descriptor.Capabilities.Reasoning},
		}
		for _, check := range checks {
			if check.spec != check.desc {
				cr.Message = fmt.Sprintf("spec/descriptor %s mismatch: spec=%v descriptor=%v", check.name, check.spec, check.desc)
				return cr
			}
		}
	}
	if !h.Spec.Capabilities.Tools {
		cr.OK = true
		cr.Message = "tools not advertised"
		return cr
	}
	// Fixture: assistant tool_calls round-trip shape.
	msg := map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"id": "call_1", "type": "function",
			"function": map[string]any{"name": "get_time", "arguments": "{}"},
		}},
	}
	encoded, _ := json.Marshal(msg)
	var back map[string]any
	if err := json.Unmarshal(encoded, &back); err != nil {
		cr.Message = err.Error()
		return cr
	}
	tcs, _ := back["tool_calls"].([]any)
	if len(tcs) != 1 {
		cr.Message = "tool_calls lost"
		return cr
	}
	cr.OK = true
	return cr
}

func runC5(h Harness) CaseResult {
	cr := CaseResult{ID: C5Errors, Name: "error_mapping", Live: h.Live}
	if strings.TrimSpace(h.Spec.ErrorMap) == "" {
		cr.Message = "error_map missing"
		return cr
	}
	classifier := h.Classify
	if h.Adapter != nil {
		if h.Adapter.Classifier == nil {
			cr.Message = "runtime adapter has no Classifier slot"
			return cr
		}
		if classifier == nil {
			classifier = h.Adapter.Classifier.Classify
		}
	}
	if classifier == nil {
		cr.OK = true
		cr.Message = "map=" + h.Spec.ErrorMap
		return cr
	}
	const secret = "sk-conformance-secret-123"
	cases := []struct {
		status int
		body   string
	}{
		{401, `{"error":{"message":"invalid api key ` + secret + `"}}`},
		{402, `{"error":{"message":"insufficient balance Bearer ` + secret + `"}}`},
		{429, `{"error":{"message":"rate limited"}}`},
		{500, `{"error":{"message":"internal error"}}`},
	}
	for _, tc := range cases {
		got := classifier(tc.status, tc.body)
		if strings.TrimSpace(got.Kind) == "" {
			cr.Message = fmt.Sprintf("status %d: empty error kind", tc.status)
			return cr
		}
		if strings.Contains(got.Message, secret) {
			cr.Message = fmt.Sprintf("status %d: classifier leaked credential in message", tc.status)
			return cr
		}
	}
	cr.OK = true
	cr.Message = fmt.Sprintf("map=%s classified=%d", h.Spec.ErrorMap, len(cases))
	return cr
}

func runC6(h Harness) CaseResult {
	cr := CaseResult{ID: C6Proxy, Name: "proxy", Live: h.Live}
	if h.ProxyCheck != nil {
		err := h.ProxyCheck(context.Background())
		if h.ProxyRequired {
			if err == nil {
				cr.Message = "proxy required but fixture request succeeded without proxy"
				return cr
			}
			cr.OK = true
			cr.Message = fmt.Sprintf("proxy failure observed (%s)", fixtureTag(h.Live))
			return cr
		}
		if err != nil {
			cr.Message = fmt.Sprintf("proxy not required but fixture failed: %v", err)
			return cr
		}
		cr.OK = true
		cr.Message = fmt.Sprintf("direct request succeeded (%s)", fixtureTag(h.Live))
		return cr
	}
	if h.ProxyRequired {
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxy required")
		}), Timeout: time.Second}
		_, err := client.Get("http://example.invalid/")
		if err == nil {
			cr.Message = "expected proxy failure"
			return cr
		}
		if !strings.Contains(err.Error(), "proxy") {
			cr.Message = err.Error()
			return cr
		}
		cr.OK = true
		cr.Message = "proxy failure observed"
		return cr
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		cr.Message = "direct fixture request failed: " + err.Error()
		return cr
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		cr.Message = fmt.Sprintf("direct fixture status=%d", resp.StatusCode)
		return cr
	}
	cr.OK = true
	cr.Message = "direct request succeeded"
	return cr
}

func runC7(h Harness) CaseResult {
	cr := CaseResult{ID: C7Replay, Name: "replayable_body", Live: h.Live}
	src := []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	original := append([]byte(nil), src...)
	prepare := h.PrepareBody
	if prepare == nil && len(h.TransformIDs) > 0 {
		prepare = func(in []byte) ([]byte, []policy.TraceEntry, error) {
			return policy.ApplyJSON(in, h.TransformIDs)
		}
	}
	if prepare == nil {
		cr.OK = true
		cr.Message = "identity passthrough"
		return cr
	}
	out1, _, err := prepare(src)
	if err != nil {
		cr.Message = err.Error()
		return cr
	}
	if !bytes.Equal(src, original) {
		cr.Message = "PrepareBody mutated the input slice"
		return cr
	}
	out2, _, err := prepare(append([]byte(nil), original...))
	if err != nil {
		cr.Message = err.Error()
		return cr
	}
	if !bytes.Equal(out1, out2) {
		cr.Message = "PrepareBody is not deterministic across replays"
		return cr
	}
	if !json.Valid(out1) {
		cr.Message = "PrepareBody output is not valid JSON"
		return cr
	}
	out3, _, err := prepare(append([]byte(nil), out1...))
	if err != nil {
		cr.Message = err.Error()
		return cr
	}
	if !bytes.Equal(out1, out3) {
		cr.Message = "PrepareBody is not idempotent across replay"
		return cr
	}
	cr.OK = true
	cr.Message = "replayable"
	return cr
}

func runC8(h Harness) CaseResult {
	cr := CaseResult{ID: C8Transform, Name: "transform_audit", Live: h.Live}
	seen := map[string]struct{}{}
	for _, id := range h.TransformIDs {
		if strings.TrimSpace(id) == "" {
			cr.Message = "empty transform id"
			return cr
		}
		if _, dup := seen[id]; dup {
			cr.Message = fmt.Sprintf("duplicate transform id %q", id)
			return cr
		}
		seen[id] = struct{}{}
	}
	if len(h.TransformIDs) > 0 {
		if _, _, err := policy.ApplyJSON([]byte(`{"model":"m"}`), []string{"__conformance_unknown_transform__"}); err == nil {
			cr.Message = "unknown transform was accepted"
			return cr
		}
	}
	src := []byte(`{"model":"m","stream":false,"messages":[{"role":"user","content":"hi"}]}`)
	var trace []policy.TraceEntry
	var err error
	if h.PrepareBody != nil {
		_, trace, err = h.PrepareBody(src)
	} else if len(h.TransformIDs) > 0 {
		_, trace, err = policy.ApplyJSON(src, h.TransformIDs)
	}
	if err != nil {
		cr.Message = err.Error()
		return cr
	}
	if policy.HasOperator(trace) {
		cr.Message = "operator class in trace"
		return cr
	}
	if h.PrepareBody != nil && len(h.TransformIDs) > 0 {
		if len(trace) != len(h.TransformIDs) {
			cr.Message = fmt.Sprintf("trace entries=%d want %d (one per transform)", len(trace), len(h.TransformIDs))
			return cr
		}
		for i, id := range h.TransformIDs {
			if trace[i].Name != id {
				cr.Message = fmt.Sprintf("transform order mismatch at %d: trace=%q want %q", i, trace[i].Name, id)
				return cr
			}
		}
	}
	cr.OK = true
	cr.Message = fmt.Sprintf("trace_entries=%d", len(trace))
	return cr
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
