package providers

import (
	"context"
	"errors"
	"fmt"
	"github.com/caigee-cmd/cli2api/internal/translate"
	"io"
	"net/http"
	"testing"
	"time"
)

type testProviderChat struct{}

func (testProviderChat) ChatNonStream(context.Context, string, translate.ChatRequest) (ChatOutcome, error) {
	return ChatOutcome{}, ErrUnsupported
}

func TestCheckinContractCarriesProviderRequestIDFromResult(t *testing.T) {
	contract := CheckinContractFromResult(CheckinResult{
		Status: "success", RewardCredits: 3, ProviderRequestID: "req-upstream-42",
	}, CheckinSourceClaim)
	if contract.ProviderRequestID != "req-upstream-42" {
		t.Fatalf("ProviderRequestID = %q, want req-upstream-42", contract.ProviderRequestID)
	}
}

func (testProviderChat) ChatStream(context.Context, string, translate.ChatRequest) (*http.Response, ResolvedChat, error) {
	return nil, ResolvedChat{}, ErrUnsupported
}

type testEmbeddingsProvider struct{}

func (testEmbeddingsProvider) Embed(_ context.Context, _ string, req EmbeddingsRequest, _ RequestOptions) (EmbeddingsResponse, error) {
	return EmbeddingsResponse{Model: req.Model, Data: []EmbeddingData{{Index: 0, Vector: []float64{1, 2}}}}, nil
}

type testGeminiStream struct{}

func (testGeminiStream) Next(context.Context) (GeminiResponse, error) {
	return GeminiResponse{}, io.EOF
}
func (testGeminiStream) Close() error { return nil }

type testGeminiProvider struct{}

func (testGeminiProvider) GenerateContent(_ context.Context, _ string, req GeminiRequest, _ RequestOptions) (GeminiResponse, error) {
	return GeminiResponse{ModelVersion: req.Model}, nil
}

func (testGeminiProvider) StreamGenerateContent(context.Context, string, GeminiRequest, RequestOptions) (GeminiStream, error) {
	return testGeminiStream{}, nil
}

func TestCapabilityMatrixDefaultsDenyAndSupportsAliases(t *testing.T) {
	t.Parallel()

	var zero CapabilityMatrix
	for _, capability := range []string{
		CapabilityChat, CapabilityMessages, CapabilityResponses, CapabilityEmbeddings,
		CapabilityGemini, CapabilityAudio, CapabilityVideo, CapabilityStream,
		CapabilityModels, CapabilityTools, CapabilityReasoning, CapabilityMultimodal,
		CapabilityUsage, "unknown", "",
	} {
		if zero.Supports(capability) {
			t.Fatalf("zero matrix must deny %q", capability)
		}
	}

	matrix := CapabilityMatrix{
		Chat: true, Messages: true, Responses: true, Embeddings: true, Gemini: true,
		Audio: true, Video: true, Stream: true, Models: true, Tools: true,
		Reasoning: true, Multimodal: true, Usage: true,
	}
	for _, capability := range []string{
		"chat", "messages", "responses", "embedding", "gemini_generate_content",
		"audio", "video", "streaming", "model", "tool", "reasoning", "images", "usage",
	} {
		if !matrix.Supports(capability) {
			t.Fatalf("matrix should support alias %q", capability)
		}
	}
	if matrix.Supports("totally_unknown") {
		t.Fatal("unknown capability must remain denied")
	}

	intersection := matrix.Intersect(CapabilityMatrix{Chat: true, Tools: true})
	if !intersection.Chat || !intersection.Tools || intersection.Embeddings || intersection.Gemini {
		t.Fatalf("unexpected intersection: %+v", intersection)
	}

	err := zero.Check("embeddings")
	if err == nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Check() error = %v, want ErrUnsupported", err)
	}
	var typed *TypedUpstreamError
	if !errors.As(err, &typed) || typed.Code != UnsupportedCapabilityCode || typed.Failover {
		t.Fatalf("Check() typed error = %#v", typed)
	}
}

func TestAdapterCapabilityMatrixRequiresActualSlots(t *testing.T) {
	t.Parallel()

	declaredWithoutSlot := Adapter{
		ID: "test-declared-only",
		DeclaredCapabilities: CapabilityMatrix{
			Chat: true, Embeddings: true, Gemini: true, Audio: true,
		},
	}
	m := declaredWithoutSlot.CapabilityMatrix()
	if m.Chat || m.Embeddings || m.Gemini {
		t.Fatalf("declaration without slots must not grant protocol support: %+v", m)
	}
	if m.Audio {
		t.Fatal("audio declaration without a real implementation must fail closed")
	}
	if declaredWithoutSlot.Supports("embeddings") || declaredWithoutSlot.Supports("gemini") {
		t.Fatal("unsupported protocol slots must not be reported as supported")
	}

	withSlots := Adapter{
		ID:         "test-with-slots",
		Chat:       testProviderChat{},
		Embeddings: testEmbeddingsProvider{},
		Gemini:     testGeminiProvider{},
	}
	m = withSlots.CapabilityMatrix()
	if !m.Chat || !m.Embeddings || !m.Gemini || !m.Stream {
		t.Fatalf("slots must produce protocol capabilities: %+v", m)
	}
	if !withSlots.Supports("embeddings") || !withSlots.Supports("gemini") {
		t.Fatal("non-nil embeddings/gemini slots must be reported as supported")
	}
	if err := ValidateAdapterCapabilities(withSlots); err != nil {
		t.Fatalf("valid adapter failed validation: %v", err)
	}
	if withSlots.Supports("audio") || withSlots.Supports("video") {
		t.Fatal("audio/video must remain denied without a real implementation")
	}

	translated := Adapter{
		ID:   "test-translated",
		Chat: testProviderChat{},
		DeclaredCapabilities: CapabilityMatrix{
			Messages: true, Responses: true,
		},
	}
	m = translated.CapabilityMatrix()
	if !m.Messages || !m.Responses {
		t.Fatalf("explicit translated protocol declarations were lost: %+v", m)
	}
	if err := ValidateAdapterCapabilities(translated); err != nil {
		t.Fatalf("explicit translated adapter failed validation: %v", err)
	}
}

func TestProviderDescriptorAndCapabilityRegistry(t *testing.T) {
	t.Parallel()

	codex := mustDescriptor("codex").CapabilityMatrix()
	if !codex.Chat || !codex.Responses || !codex.Tools || !codex.Models || !codex.Usage {
		t.Fatalf("unexpected codex matrix: %+v", codex)
	}
	if codex.Embeddings || codex.Gemini || codex.Audio || codex.Video || codex.Messages {
		t.Fatalf("codex must not claim unsupported protocol/media capabilities: %+v", codex)
	}
	custom := mustDescriptor("custom").CapabilityMatrix()
	if !custom.Messages || !custom.Responses {
		t.Fatalf("custom should declare native messages/responses: %+v", custom)
	}
	if mustDescriptor("workbuddy").SupportsCapability("responses") {
		t.Fatal("workbuddy has no native responses declaration")
	}
	if !mustDescriptor("workbuddy").SupportsCapability("tools") {
		t.Fatal("workbuddy descriptor should retain tools capability")
	}

	registry := NewCapabilityRegistry()
	if matrix, ok := registry.Matrix("muse"); !ok || !matrix.Responses {
		t.Fatalf("muse alias should resolve to meta matrix, got %+v ok=%v", matrix, ok)
	}
	if registry.Supports("codex", "embeddings") {
		t.Fatal("descriptor registry must not invent embeddings support")
	}

	adapter := Adapter{ID: "demo-provider", Embeddings: testEmbeddingsProvider{}}
	if err := registry.RegisterAdapter(adapter); err != nil {
		t.Fatalf("RegisterAdapter: %v", err)
	}
	if !registry.Supports("demo-provider", "embeddings") {
		t.Fatal("registered adapter matrix was not queryable")
	}
	if registry.Supports("demo-provider", "gemini") {
		t.Fatal("unregistered capability must stay denied")
	}
}

func TestTypedUpstreamErrorLegacyCompatibility(t *testing.T) {
	t.Parallel()

	legacy := &Error{
		Kind: "rate_limit", Code: "rate_limited", Status: 429,
		Message: "slow down", RetryAfter: 1500 * time.Millisecond,
	}
	typed := legacy.ToTypedUpstreamError()
	if typed == nil || typed.Kind != legacy.Kind || typed.Code != legacy.Code ||
		typed.Status != legacy.Status || typed.RetryAfter != legacy.RetryAfter ||
		typed.Source != ErrorSourceUpstream || !typed.Failover {
		t.Fatalf("legacy conversion lost fields: %+v", typed)
	}
	if typed.RetryAfterSeconds() != 2 {
		t.Fatalf("RetryAfterSeconds = %d, want 2", typed.RetryAfterSeconds())
	}

	var projected *Error
	if !errors.As(typed, &projected) || projected == nil || projected.Code != legacy.Code {
		t.Fatalf("errors.As(*Error) failed: %#v", projected)
	}
	var adapted *TypedUpstreamError
	if !errors.As(legacy, &adapted) || adapted == nil || adapted.Code != legacy.Code {
		t.Fatalf("errors.As(*TypedUpstreamError) failed: %#v", adapted)
	}
	if got, ok := AsTypedUpstreamError(fmt.Errorf("wrapped: %w", legacy)); !ok || got.Code != legacy.Code {
		t.Fatalf("AsTypedUpstreamError(legacy) = %#v, ok=%v", got, ok)
	}

	unsupported := &TypedUpstreamError{
		Kind: "invalid_request", Code: UnsupportedCapabilityCode,
		Source: ErrorSourceGateway, Status: 501, Message: "unsupported",
		Failover: false, Cause: ErrUnsupported,
	}
	withoutCause := &TypedUpstreamError{Code: UnsupportedCapabilityCode}
	if !errors.Is(withoutCause, ErrUnsupported) {
		t.Fatal("unsupported capability code must match ErrUnsupported even without Cause")
	}
	if !errors.Is(unsupported, ErrUnsupported) {
		t.Fatal("TypedUpstreamError must preserve its cause for errors.Is")
	}
	if unsupported.Failover || unsupported.Source != ErrorSourceGateway {
		t.Fatalf("structured policy fields changed: %+v", unsupported)
	}
	if got, ok := AsTypedUpstreamError(unsupported); !ok || got != unsupported {
		t.Fatalf("AsTypedUpstreamError(typed) = %#v, ok=%v", got, ok)
	}
}

func TestQuotaFactUnknownIsNotZero(t *testing.T) {
	t.Parallel()

	unknown := UnknownQuotaFact("provider-api")
	if !unknown.IsUnknown() || unknown.EffectiveConfidence() != QuotaConfidenceUnknown {
		t.Fatalf("unexpected unknown fact: %+v", unknown)
	}
	if _, ok := unknown.RemainingKnown(); ok {
		t.Fatal("unknown quota must not expose a numeric remaining value")
	}
	if _, ok := unknown.AuthoritativeRemaining(); ok {
		t.Fatal("unknown quota must not be authoritative")
	}
	if unknown.Exhausted() || unknown.HasCapacityEvidence() {
		t.Fatal("unknown quota must not be treated as zero/exhausted or capacity evidence")
	}
	zero := 0.0
	unknownWithRawZero := QuotaFact{Confidence: QuotaConfidenceUnknown, Remaining: &zero}
	if unknownWithRawZero.Exhausted() {
		t.Fatal("unknown quota with a raw zero must still not be exhausted")
	}

	confirmedZero := QuotaFact{
		Unit: "credits", Remaining: &zero, Total: Float64Ptr(10),
		Confidence: QuotaConfidenceConfirmed, Source: "provider-api",
		RawPayloadHash: "sha256:abc", FetchedAt: "2026-12-24T00:00:00Z",
		Windows: []QuotaWindow{{ID: "daily", Remaining: 0, Total: 10}},
	}
	if !confirmedZero.Exhausted() {
		t.Fatal("confirmed zero remaining must be exhausted")
	}
	if got, ok := confirmedZero.AuthoritativeRemaining(); !ok || got != 0 {
		t.Fatalf("authoritative remaining = %v ok=%v", got, ok)
	}
	if confirmedZero.HasCapacityEvidence() {
		t.Fatal("confirmed zero remaining must not prove capacity")
	}

	estimated := QuotaFact{Remaining: Float64Ptr(4), Confidence: QuotaConfidenceEstimated}
	if got, ok := estimated.RemainingKnown(); !ok || got != 4 {
		t.Fatalf("estimated remaining should be readable, got %v ok=%v", got, ok)
	}
	if _, ok := estimated.AuthoritativeRemaining(); ok {
		t.Fatal("estimated quota must not be authoritative")
	}
	if err := (QuotaFact{Confidence: "guess"}).Validate(); err == nil {
		t.Fatal("invalid confidence must fail validation")
	}
	if err := (QuotaFact{}).Validate(); err != nil {
		t.Fatalf("zero confidence should normalize to unknown: %v", err)
	}
	cloned := confirmedZero.Clone()
	*cloned.Remaining = 3
	if *confirmedZero.Remaining != 0 {
		t.Fatal("Clone must deep-copy Remaining")
	}
}

func TestCheckinContractStatesAndClaimEvidence(t *testing.T) {
	t.Parallel()

	valid := []CheckinStatus{
		CheckinStatusPending, CheckinStatusClaiming, CheckinStatusSuccess,
		CheckinStatusAlready, CheckinStatusPendingVerification, CheckinStatusError,
	}
	for _, status := range valid {
		if !status.Valid() {
			t.Fatalf("status %q should be valid", status)
		}
	}
	if CheckinStatus("unknown").Valid() {
		t.Fatal("unknown status must be invalid")
	}

	pending := CheckinContract{Status: CheckinStatusPending}
	if !pending.CanTransition(CheckinStatusClaiming) {
		t.Fatal("pending -> claiming should be allowed")
	}
	if pending.CanTransition(CheckinStatusSuccess) {
		t.Fatal("pending -> success must require claiming")
	}
	claiming, err := pending.Transition(CheckinStatusClaiming)
	if err != nil {
		t.Fatal(err)
	}
	success, err := claiming.Transition(CheckinStatusSuccess)
	if err != nil {
		t.Fatal(err)
	}
	if !success.Status.IsTerminal() {
		t.Fatal("success should be terminal")
	}
	if success.CanTransition(CheckinStatusClaiming) {
		t.Fatal("success must not return to claiming")
	}

	statusOnly := CheckinContract{
		Status: CheckinStatusAlready, VerifiedAt: "2026-12-24T00:00:00Z",
		Source: CheckinSourceStatus,
	}
	if statusOnly.CanWriteClaimTime() {
		t.Fatal("status-only already must not write real claim time")
	}
	verified := CheckinContract{
		Status: CheckinStatusAlready, VerifiedAt: "2026-12-24T00:00:00Z",
		Source: CheckinSourceRecheck, ProviderRequestID: "req-1", Reward: 5,
	}
	if !verified.CanWriteClaimTime() {
		t.Fatal("reliable already recheck should be able to write claim time")
	}
	if verified.Validate() != nil {
		t.Fatal("verified contract should validate")
	}

	adapted := CheckinContractFromResult(CheckinResult{Status: "already", RewardCredits: 5}, CheckinSourceStatus)
	if adapted.Status != CheckinStatusAlready || adapted.Reward != 5 || adapted.CanWriteClaimTime() {
		t.Fatalf("unexpected adapted contract: %+v", adapted)
	}
}

func TestCapabilityRegistryRejectsUnimplementedDeclarations(t *testing.T) {
	t.Parallel()
	registry := NewCapabilityRegistry()
	for _, capability := range []string{CapabilityEmbeddings, CapabilityGemini, CapabilityAudio, CapabilityVideo} {
		if err := registry.Register("fake-"+capability, CapabilityMatrix{Chat: true, Audio: true, Video: true}); err == nil {
			t.Fatalf("registry accepted %s declaration without implementation", capability)
		}
	}
	if err := registry.Register("fake-chat", CapabilityMatrix{Chat: true, Stream: true}); err != nil {
		t.Fatalf("feature-only registration failed: %v", err)
	}
	for _, capability := range []string{CapabilityEmbeddings, CapabilityGemini, CapabilityAudio, CapabilityVideo} {
		d := Adapter{ID: "fake-" + capability, DeclaredCapabilities: CapabilityMatrix{Chat: true}}.CapabilityMatrix()
		if d.Supports(capability) {
			t.Fatalf("adapter matrix invented %s", capability)
		}
	}
	adapter := Adapter{ID: "slotless", DeclaredCapabilities: CapabilityMatrix{Audio: true, Video: true, Embeddings: true, Gemini: true}}
	if err := ValidateAdapterCapabilities(adapter); err != nil {
		t.Fatalf("zero-slot adapter should validate with fail-closed matrix: %v", err)
	}
	adapter.Chat = testProviderChat{}
	adapter.DeclaredCapabilities = CapabilityMatrix{Chat: true}
	if err := ValidateAdapterCapabilities(adapter); err != nil {
		t.Fatalf("chat-only adapter should validate: %v", err)
	}
	adapter.Embeddings = testEmbeddingsProvider{}
	adapter.DeclaredCapabilities.Embeddings = true
	if err := ValidateAdapterCapabilities(adapter); err != nil {
		t.Fatalf("validated embeddings slot rejected: %v", err)
	}
}
