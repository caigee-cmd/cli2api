package conformance_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/conformance"
	"github.com/caigee-cmd/cli2api/internal/core/policy"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providerspec"
	"github.com/caigee-cmd/cli2api/internal/translate"
)

func baseSpec() providerspec.Spec {
	return providerspec.Spec{
		ID:      "probe",
		Label:   "Probe",
		Runtime: providerspec.RuntimeInProcess,
		Dialect: providerspec.DialectOpenAIChat,
		Capabilities: providerspec.Capabilities{
			Chat: true, Stream: true, Tools: true, ModelCatalog: true, Usage: true,
		},
		Regions:          []providerspec.Region{{ID: "r", Label: "R"}},
		DefaultRegion:    "r",
		Catalog:          providerspec.CatalogBlock{Source: providerspec.CatalogAPI, Path: "/v1/models"},
		TransformProfile: providerspec.ProfileCompat,
		Quota:            providerspec.QuotaBlock{Probe: providerspec.QuotaAPI},
		ErrorMap:         "openai",
	}
}

type fakeChat struct{}

func (fakeChat) ChatNonStream(context.Context, string, translate.ChatRequest) (providers.ChatOutcome, error) {
	return providers.ChatOutcome{Content: "ok", FinishReason: "stop"}, nil
}

func (fakeChat) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, providers.ResolvedChat, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"choices\":[]}\n\ndata: [DONE]\n\n")),
	}, providers.ResolvedChat{}, nil
}

func fakeModels(context.Context, string) ([]providers.ModelInfo, error) {
	return []providers.ModelInfo{{NativeModel: "m", PublicModel: "m"}}, nil
}

type fakeClassifier struct{}

func (fakeClassifier) Classify(status int, body string) providers.ClassifiedError {
	kind := "unavailable"
	switch status {
	case 401:
		kind = "auth"
	case 402:
		kind = "quota"
	case 429:
		kind = "rate_limit"
	}
	return providers.ClassifiedError{Kind: kind, Status: status, Message: providers.RedactUpstreamBody(body, 500)}
}

func caseByID(t *testing.T, res conformance.Result, id conformance.CaseID) conformance.CaseResult {
	t.Helper()
	for _, c := range res.Cases {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("case %s missing", id)
	return conformance.CaseResult{}
}

func TestHarnessCapabilityMismatchesAreRejected(t *testing.T) {
	adapter := providers.Adapter{ID: "probe", Chat: fakeChat{}, Classifier: fakeClassifier{}}
	spec := baseSpec()

	res := conformance.Run(context.Background(), conformance.Harness{Spec: spec, Adapter: &adapter})
	if c := caseByID(t, res, conformance.C1Catalog); c.OK || !strings.Contains(c.Message, "Models slot") {
		t.Fatalf("C1 should reject missing Models slot: %+v", c)
	}

	noChat := spec
	noChat.Capabilities.Chat = false
	res = conformance.Run(context.Background(), conformance.Harness{Spec: noChat, Adapter: &adapter})
	if c := caseByID(t, res, conformance.C2NonStream); c.OK || !strings.Contains(c.Message, "Chat slot") {
		t.Fatalf("C2 should reject Chat capability mismatch: %+v", c)
	}

	extraModels := spec
	extraModels.Capabilities.ModelCatalog = false
	extraModels.Catalog.Source = providerspec.CatalogManual
	modelAdapter := adapter
	modelAdapter.Models = modelProvider{}
	res = conformance.Run(context.Background(), conformance.Harness{Spec: extraModels, Adapter: &modelAdapter})
	if c := caseByID(t, res, conformance.C1Catalog); c.OK || !strings.Contains(c.Message, "Models slot") {
		t.Fatalf("C1 should reject adapter Models slot when spec disables model_catalog: %+v", c)
	}
}

func TestHarnessNativeEntryAdvertisingIsVerified(t *testing.T) {
	adapter := providers.Adapter{ID: "probe", Chat: fakeChat{}, Models: modelProvider{}, Classifier: fakeClassifier{}}
	spec := baseSpec()
	spec.NativeEntries = []string{"chat"}

	res := conformance.Run(context.Background(), conformance.Harness{Spec: spec, Adapter: &adapter})
	if c := caseByID(t, res, conformance.C3Stream); c.OK || !strings.Contains(c.Message, "native") {
		t.Fatalf("C3 should reject native entry without NativeChat slot: %+v", c)
	}

	withSlot := adapter
	withSlot.NativeChat = nativeChatStub{}
	res = conformance.Run(context.Background(), conformance.Harness{Spec: spec, Adapter: &withSlot})
	if c := caseByID(t, res, conformance.C3Stream); !c.OK {
		t.Fatalf("C3 rejected matching native entry: %+v", c)
	}

	noEntry := spec
	noEntry.NativeEntries = nil
	res = conformance.Run(context.Background(), conformance.Harness{Spec: noEntry, Adapter: &withSlot})
	if c := caseByID(t, res, conformance.C3Stream); c.OK || !strings.Contains(c.Message, "native") {
		t.Fatalf("C3 should reject NativeChat slot not advertised by spec: %+v", c)
	}
}

type modelProvider struct{}

func (modelProvider) Models(ctx context.Context, accountID string) ([]providers.ModelInfo, error) {
	return fakeModels(ctx, accountID)
}

type nativeChatStub struct{}

func (nativeChatStub) ChatStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, providers.RequestOptions) (*http.Response, providers.ResolvedChat, error) {
	return nil, providers.ResolvedChat{}, providers.ErrUnsupported
}

func TestHarnessFixtureHooksStayDistinctFromLive(t *testing.T) {
	adapter := providers.Adapter{ID: "probe", Chat: fakeChat{}, Models: modelProvider{}, Classifier: fakeClassifier{}}
	h := conformance.Harness{
		Spec:    baseSpec(),
		Adapter: &adapter,
		Live:    false,
		CatalogModels: func(ctx context.Context) ([]providers.ModelInfo, error) {
			return fakeModels(ctx, "fixture")
		},
		ChatNonStream: func(ctx context.Context) (providers.ChatOutcome, error) {
			return providers.ChatOutcome{Content: "ok", FinishReason: "stop"}, nil
		},
		ChatStream: func(ctx context.Context) (*http.Response, error) {
			return &http.Response{Body: io.NopCloser(strings.NewReader("data: {\"choices\":[]}\n\ndata: [DONE]\n\n"))}, nil
		},
		ProxyCheck: func(context.Context) error { return nil },
	}
	res := conformance.Run(context.Background(), h)
	if !res.OK {
		for _, c := range res.Cases {
			if !c.OK {
				t.Errorf("%s: %s", c.ID, c.Message)
			}
		}
	}
	if res.Live {
		t.Fatal("fixture run must report Live=false")
	}
	if c := caseByID(t, res, conformance.C2NonStream); !strings.Contains(c.Message, "(fixture)") {
		t.Fatalf("C2 message should label fixture: %+v", c)
	}

	h.Live = true
	live := conformance.Run(context.Background(), h)
	if c := caseByID(t, live, conformance.C3Stream); !c.Live || !strings.Contains(c.Message, "(live)") {
		t.Fatalf("C3 live run not labelled: %+v", c)
	}
}

func TestHarnessRejectsNonSSEAndEmptyOutcomes(t *testing.T) {
	adapter := providers.Adapter{ID: "probe", Chat: fakeChat{}, Models: modelProvider{}, Classifier: fakeClassifier{}}
	h := conformance.Harness{
		Spec:    baseSpec(),
		Adapter: &adapter,
		ChatNonStream: func(context.Context) (providers.ChatOutcome, error) {
			return providers.ChatOutcome{}, nil
		},
		ChatStream: func(context.Context) (*http.Response, error) {
			return &http.Response{Body: io.NopCloser(strings.NewReader(`{"choices":[]}`))}, nil
		},
	}
	res := conformance.Run(context.Background(), h)
	if c := caseByID(t, res, conformance.C2NonStream); c.OK {
		t.Fatal("C2 accepted an empty non-stream outcome")
	}
	if c := caseByID(t, res, conformance.C3Stream); c.OK || !strings.Contains(c.Message, "not SSE") {
		t.Fatalf("C3 accepted non-SSE stream body: %+v", c)
	}
}

func TestHarnessClassifierRedactionChecked(t *testing.T) {
	leaky := providers.Adapter{
		ID: "probe", Chat: fakeChat{}, Models: modelProvider{},
		Classifier: leakyClassifier{},
	}
	res := conformance.Run(context.Background(), conformance.Harness{Spec: baseSpec(), Adapter: &leaky})
	if c := caseByID(t, res, conformance.C5Errors); c.OK || !strings.Contains(c.Message, "leaked credential") {
		t.Fatalf("C5 should reject a classifier that leaks credentials: %+v", c)
	}
}

type leakyClassifier struct{}

func (leakyClassifier) Classify(status int, body string) providers.ClassifiedError {
	return providers.ClassifiedError{Kind: "auth", Status: status, Message: body}
}

func TestHarnessProxyCheckSemantics(t *testing.T) {
	spec := baseSpec()
	h := conformance.Harness{
		Spec:          spec,
		ProxyRequired: true,
		ProxyCheck:    func(context.Context) error { return nil },
	}
	res := conformance.Run(context.Background(), h)
	if c := caseByID(t, res, conformance.C6Proxy); c.OK {
		t.Fatal("C6 accepted a working proxy for a proxy-required provider")
	}

	h.ProxyRequired = false
	h.ProxyCheck = func(context.Context) error { return errors.New("proxy required") }
	res = conformance.Run(context.Background(), h)
	if c := caseByID(t, res, conformance.C6Proxy); c.OK {
		t.Fatal("C6 accepted a proxy failure for a provider that does not require a proxy")
	}
}

func TestHarnessTransformOrderAndReplayChecked(t *testing.T) {
	nameA := "conformance.test.order_a"
	nameB := "conformance.test.order_b"
	if err := policy.Register(nameA, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		body["a"] = true
		return policy.TraceEntry{Name: nameA, Class: policy.ClassProtocol}
	}); err != nil {
		t.Fatal(err)
	}
	if err := policy.Register(nameB, policy.ClassProtocol, func(body map[string]any) policy.TraceEntry {
		body["b"] = true
		return policy.TraceEntry{Name: nameB, Class: policy.ClassProtocol}
	}); err != nil {
		t.Fatal(err)
	}
	spec := baseSpec()

	// A PrepareBody whose trace order contradicts TransformIDs must fail C8.
	wrongOrder := conformance.Harness{
		Spec:         spec,
		TransformIDs: []string{nameA, nameB},
		PrepareBody: func(src []byte) ([]byte, []policy.TraceEntry, error) {
			out, trace, err := policy.ApplyJSON(src, []string{nameB, nameA})
			return out, trace, err
		},
	}
	res := conformance.Run(context.Background(), wrongOrder)
	if c := caseByID(t, res, conformance.C8Transform); c.OK || !strings.Contains(c.Message, "order mismatch") {
		t.Fatalf("C8 should reject trace order mismatch: %+v", c)
	}

	// Non-deterministic output must fail C7.
	flip := false
	nonDeterministic := conformance.Harness{
		Spec: spec,
		PrepareBody: func(src []byte) ([]byte, []policy.TraceEntry, error) {
			flip = !flip
			if flip {
				return []byte(`{"model":"a"}`), nil, nil
			}
			return []byte(`{"model":"b"}`), nil, nil
		},
	}
	res = conformance.Run(context.Background(), nonDeterministic)
	if c := caseByID(t, res, conformance.C7Replay); c.OK || !strings.Contains(c.Message, "deterministic") {
		t.Fatalf("C7 should reject non-deterministic PrepareBody: %+v", c)
	}

	duplicate := conformance.Harness{Spec: spec, TransformIDs: []string{nameA, nameA}}
	res = conformance.Run(context.Background(), duplicate)
	if c := caseByID(t, res, conformance.C8Transform); c.OK || !strings.Contains(c.Message, "duplicate") {
		t.Fatalf("C8 should reject duplicate transform ids: %+v", c)
	}
}
