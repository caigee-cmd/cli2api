package providers

import (
	"fmt"
	"strings"
	"sync"
)

// UnsupportedCapabilityCode is the single machine-readable error code emitted
// for any declared but unimplemented provider capability.
const UnsupportedCapabilityCode = "unsupported_capability"

// Canonical capability names used by CapabilityMatrix and Adapter.Supports.
// The matrix is intentionally closed: unknown names default to false.
const (
	CapabilityChat       = "chat"
	CapabilityMessages   = "messages"
	CapabilityResponses  = "responses"
	CapabilityEmbeddings = "embeddings"
	CapabilityGemini     = "gemini"
	CapabilityAudio      = "audio"
	CapabilityVideo      = "video"
	CapabilityStream     = "stream"
	CapabilityModels     = "models"
	CapabilityTools      = "tools"
	CapabilityReasoning  = "reasoning"
	CapabilityMultimodal = "multimodal"
	CapabilityUsage      = "usage"
)

// CapabilityMatrix declares what a provider can serve. Its zero value denies
// every capability; callers must opt in explicitly. Protocol capabilities are
// kept separate from model-level features so a provider cannot silently gain a
// route merely because it has a chat implementation.
type CapabilityMatrix struct {
	Chat       bool `json:"chat"`
	Messages   bool `json:"messages"`
	Responses  bool `json:"responses"`
	Embeddings bool `json:"embeddings"`
	Gemini     bool `json:"gemini"`
	Audio      bool `json:"audio"`
	Video      bool `json:"video"`

	Stream     bool `json:"stream,omitempty"`
	Models     bool `json:"models,omitempty"`
	Tools      bool `json:"tools,omitempty"`
	Reasoning  bool `json:"reasoning,omitempty"`
	Multimodal bool `json:"multimodal,omitempty"`
	Usage      bool `json:"usage,omitempty"`
}

func normalizeCapabilityName(capability string) string {
	value := strings.ToLower(strings.TrimSpace(capability))
	value = strings.ReplaceAll(value, "-", "_")
	value = strings.ReplaceAll(value, " ", "_")
	return value
}

// Supports reports whether capability is declared. Unknown and empty names
// always return false. Common singular/wire aliases are accepted so callers do
// not need a second hand-maintained switch.
func (m CapabilityMatrix) Supports(capability string) bool {
	switch normalizeCapabilityName(capability) {
	case CapabilityChat, "chat_completions", "chat_completion":
		return m.Chat
	case CapabilityMessages, "message", "anthropic", "anthropic_messages":
		return m.Messages
	case CapabilityResponses, "response", "openai_responses":
		return m.Responses
	case CapabilityEmbeddings, "embedding":
		return m.Embeddings
	case CapabilityGemini, "gemini_generate_content", "gemini_stream_generate_content", "generate_content", "stream_generate_content":
		return m.Gemini
	case CapabilityAudio, "audio_input", "audio_output":
		return m.Audio
	case CapabilityVideo, "video_input", "video_output":
		return m.Video
	case CapabilityStream, "streaming":
		return m.Stream
	case CapabilityModels, "model", "model_catalog":
		return m.Models
	case CapabilityTools, "tool":
		return m.Tools
	case CapabilityReasoning, "reason":
		return m.Reasoning
	case CapabilityMultimodal, "image", "images", "vision":
		return m.Multimodal
	case CapabilityUsage, "token_usage":
		return m.Usage
	default:
		return false
	}
}

// Check returns a structured, fail-closed unsupported-capability error when the
// matrix does not declare capability. The returned error wraps ErrUnsupported
// so existing callers can use errors.Is.
func (m CapabilityMatrix) Check(capability string) error {
	if m.Supports(capability) {
		return nil
	}
	name := strings.TrimSpace(capability)
	if name == "" {
		name = "requested capability"
	}
	return &TypedUpstreamError{
		Kind:     "invalid_request",
		Code:     UnsupportedCapabilityCode,
		Source:   ErrorSourceGateway,
		Status:   501,
		Message:  fmt.Sprintf("provider capability %q is not supported", name),
		Failover: false,
		Cause:    ErrUnsupported,
	}
}

// Require is an explicit-name alias for Check.
func (m CapabilityMatrix) Require(capability string) error { return m.Check(capability) }

// Intersect returns the capabilities declared by both matrices. Aggregated
// model members use this instead of trusting a stale union snapshot.
func (m CapabilityMatrix) Intersect(other CapabilityMatrix) CapabilityMatrix {
	return CapabilityMatrix{
		Chat:       m.Chat && other.Chat,
		Messages:   m.Messages && other.Messages,
		Responses:  m.Responses && other.Responses,
		Embeddings: m.Embeddings && other.Embeddings,
		Gemini:     m.Gemini && other.Gemini,
		Audio:      m.Audio && other.Audio,
		Video:      m.Video && other.Video,
		Stream:     m.Stream && other.Stream,
		Models:     m.Models && other.Models,
		Tools:      m.Tools && other.Tools,
		Reasoning:  m.Reasoning && other.Reasoning,
		Multimodal: m.Multimodal && other.Multimodal,
		Usage:      m.Usage && other.Usage,
	}
}

// Equal reports exact matrix equality.
func (m CapabilityMatrix) Equal(other CapabilityMatrix) bool { return m == other }

// protocolCapabilitySlots maps protocol capabilities to the adapter slots that
// can implement them. A capability without a concrete slot is always denied.
var protocolCapabilitySlots = map[string]struct {
	check func(Adapter) bool
}{
	CapabilityChat: {
		check: func(a Adapter) bool { return a.Chat != nil || a.NativeChat != nil || a.NativeChatNonStream != nil },
	},
	CapabilityMessages: {
		check: func(a Adapter) bool {
			return (a.NativeAnthropic != nil || a.NativeAnthropicNonStream != nil) && a.AllowsNativeEntry(NativeEntryMessages)
		},
	},
	CapabilityResponses: {
		check: func(a Adapter) bool { return a.NativeResponses != nil && a.AllowsNativeEntry(NativeEntryResponses) },
	},
	CapabilityEmbeddings: {
		check: func(a Adapter) bool { return a.Embeddings != nil },
	},
	CapabilityGemini: {
		check: func(a Adapter) bool { return a.Gemini != nil },
	},
	CapabilityStream: {
		check: func(a Adapter) bool { return a.Chat != nil || a.NativeChat != nil },
	},
	CapabilityModels: {
		check: func(a Adapter) bool { return a.Models != nil },
	},
}

// protocolCapabilityNames includes media capabilities, which have no adapter
// slot implemented by the gateway today. Fail-closed is the correct default.
var protocolCapabilityNames = []string{
	CapabilityChat, CapabilityMessages, CapabilityResponses, CapabilityEmbeddings,
	CapabilityGemini, CapabilityAudio, CapabilityVideo, CapabilityStream, CapabilityModels,
}

// providerProtocolCapabilities is the declarative bridge for capabilities
// that cannot be inferred from ProviderCapabilities alone. Messages/Responses
// are intentionally limited to adapters that expose a native passthrough;
// translated gateway protocols are not silently promoted to provider support.
// Embeddings, Gemini, Audio and Video are not declared by any static
// descriptor until a real upstream implementation exists.
var providerProtocolCapabilities = map[string]CapabilityMatrix{
	"codex":       {Responses: true},
	"minimaxcode": {Messages: true},
	"meta":        {Responses: true},
	"custom":      {Messages: true, Responses: true},
}

// CapabilityMatrix derives the descriptor-level matrix from the existing
// ProviderCapabilities and the explicit protocol bridge above.
func (d ProviderDescriptor) CapabilityMatrix() CapabilityMatrix {
	m := CapabilityMatrix{
		Chat:       d.Capabilities.Chat,
		Stream:     d.Capabilities.Stream,
		Models:     d.Capabilities.ModelCatalog,
		Tools:      d.Capabilities.Tools,
		Reasoning:  d.Capabilities.Reasoning,
		Multimodal: d.Capabilities.Images,
		Usage:      d.Capabilities.Usage,
	}
	if protocol, ok := providerProtocolCapabilities[canonicalProviderID(d.ID)]; ok {
		m.Messages = protocol.Messages
		m.Responses = protocol.Responses
		m.Embeddings = protocol.Embeddings
		m.Gemini = protocol.Gemini
		m.Audio = protocol.Audio
		m.Video = protocol.Video
	}
	return m
}

// SupportsCapability is the descriptor-side query paired with
// Adapter.CapabilityMatrix.
func (d ProviderDescriptor) SupportsCapability(capability string) bool {
	return d.CapabilityMatrix().Supports(capability)
}

// Supports is a short alias for SupportsCapability.
func (d ProviderDescriptor) Supports(capability string) bool {
	return d.SupportsCapability(capability)
}

// CapabilityMatrix computes the effective matrix for an adapter. Feature bits
// come from the provider descriptor (or DeclaredCapabilities for an
// unregistered adapter), while protocol and media bits are always constrained
// by the actual optional slots. A declaration alone can never claim embeddings,
// Gemini, audio or video support without a non-nil implementation.
func (a Adapter) CapabilityMatrix() CapabilityMatrix {
	m := a.DeclaredCapabilities
	descriptor, registered := Get(a.ID)
	if registered {
		m = descriptor.CapabilityMatrix()
	}

	for _, capability := range protocolCapabilityNames {
		slot, hasSlot := protocolCapabilitySlots[capability]
		implemented := hasSlot && slot.check(a)
		if registered {
			// Descriptor declarations are authoritative. A newly added slot
			// cannot silently publish an undeclared capability; validation
			// reports the mismatch during registration/tests instead.
			setMatrixCapability(&m, capability, m.Supports(capability) && implemented)
			continue
		}
		if capability == CapabilityMessages || capability == CapabilityResponses {
			// An unregistered adapter may explicitly declare translated
			// Messages or Responses support when it has a chat implementation.
			setMatrixCapability(&m, capability, implemented || (m.Supports(capability) && a.Chat != nil))
			continue
		}
		setMatrixCapability(&m, capability, implemented)
	}
	return m
}

func setMatrixCapability(m *CapabilityMatrix, capability string, value bool) {
	switch capability {
	case CapabilityChat:
		m.Chat = value
	case CapabilityMessages:
		m.Messages = value
	case CapabilityResponses:
		m.Responses = value
	case CapabilityEmbeddings:
		m.Embeddings = value
	case CapabilityGemini:
		m.Gemini = value
	case CapabilityAudio:
		m.Audio = value
	case CapabilityVideo:
		m.Video = value
	case CapabilityStream:
		m.Stream = value
	case CapabilityModels:
		m.Models = value
	}
}

func mustDescriptor(id string) ProviderDescriptor {
	descriptor, _ := Get(id)

	return descriptor
}

// ValidateAdapterCapabilities checks that the adapter's effective matrix and
// its actual slots agree. For registered providers it also requires exact
// parity with the descriptor matrix, preventing a slot from advertising an
// undeclared capability or a descriptor from claiming a missing implementation.
func ValidateAdapterCapabilities(adapter Adapter) error {
	matrix := adapter.CapabilityMatrix()
	for _, capability := range protocolCapabilityNames {
		slot, hasSlot := protocolCapabilitySlots[capability]
		implemented := hasSlot && slot.check(adapter)
		declared := matrix.Supports(capability)
		if declared && !implemented {
			if (capability == CapabilityMessages || capability == CapabilityResponses) && adapter.Chat != nil {
				if _, registered := Get(adapter.ID); !registered {
					continue
				}
			}
			return fmt.Errorf("provider %q declares %s but has no %s implementation", adapter.ID, capability, capability)
		}
		if !declared && implemented {
			return fmt.Errorf("provider %q has a %s implementation but %s capability is not declared", adapter.ID, capability, capability)
		}
	}
	if descriptor, ok := Get(adapter.ID); ok {
		want := descriptor.CapabilityMatrix()
		if !matrix.Equal(want) {
			return fmt.Errorf("provider %q capability matrix mismatch: adapter=%+v descriptor=%+v", adapter.ID, matrix, want)
		}
	}
	return nil
}

// CapabilityRegistry stores immutable-by-value capability matrices for
// descriptors and adapters. It is safe for concurrent reads and registration.
type CapabilityRegistry struct {
	mu       sync.RWMutex
	matrices map[string]CapabilityMatrix
}

// NewCapabilityRegistry seeds the registry from every static provider
// descriptor. It is the descriptor-side counterpart to the runtime Registry.
func NewCapabilityRegistry() *CapabilityRegistry {
	r := &CapabilityRegistry{matrices: make(map[string]CapabilityMatrix)}
	for _, descriptor := range List() {
		r.matrices[canonicalProviderID(descriptor.ID)] = descriptor.CapabilityMatrix()
	}
	return r
}

// Matrix returns the matrix registered for providerID.
func (r *CapabilityRegistry) Matrix(providerID string) (CapabilityMatrix, bool) {
	if r == nil {
		return CapabilityMatrix{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	matrix, ok := r.matrices[canonicalProviderID(providerID)]
	return matrix, ok
}

// Get is an alias for Matrix.
func (r *CapabilityRegistry) Get(providerID string) (CapabilityMatrix, bool) {
	return r.Matrix(providerID)
}

// CapabilityMatrix is an explicit-name alias for Matrix.
func (r *CapabilityRegistry) CapabilityMatrix(providerID string) (CapabilityMatrix, bool) {
	return r.Matrix(providerID)
}

// Supports reports whether the registered matrix declares capability.
func (r *CapabilityRegistry) Supports(providerID, capability string) bool {
	matrix, ok := r.Matrix(providerID)
	return ok && matrix.Supports(capability)
}

// Register stores a capability matrix for a provider. Empty ids are rejected.
// Protocol and media bits are constrained to implementations on the matrix so
// a caller cannot register a capability that has no adapter slot.
func (r *CapabilityRegistry) Register(providerID string, matrix CapabilityMatrix) error {
	if r == nil {
		return fmt.Errorf("nil capability registry")
	}
	id := canonicalProviderID(providerID)
	if id == "" {
		return fmt.Errorf("provider id is required")
	}
	for _, capability := range protocolCapabilityNames {
		if !matrix.Supports(capability) {
			continue
		}
		slot, ok := protocolCapabilitySlots[capability]
		if !ok || (capability == CapabilityMessages || capability == CapabilityResponses) {
			return fmt.Errorf("provider %q cannot register %s without a validated implementation", id, capability)
		}
		_ = slot
	}
	r.mu.Lock()
	if r.matrices == nil {
		r.matrices = make(map[string]CapabilityMatrix)
	}
	r.matrices[id] = matrix
	r.mu.Unlock()
	return nil
}

// RegisterAdapter validates an adapter's matrix/slots and records its
// effective matrix. It is used by assembly tests and by callers that want a
// single registry view of adapter capabilities.
func (r *CapabilityRegistry) RegisterAdapter(adapter Adapter) error {
	if err := ValidateAdapterCapabilities(adapter); err != nil {
		return err
	}
	return r.RegisterValidated(adapter.ID, adapter.CapabilityMatrix())
}

// RegisterValidated stores a matrix already checked against real adapter slots.
func (r *CapabilityRegistry) RegisterValidated(providerID string, matrix CapabilityMatrix) error {
	if r == nil {
		return fmt.Errorf("nil capability registry")
	}
	id := canonicalProviderID(providerID)
	if id == "" {
		return fmt.Errorf("provider id is required")
	}
	r.mu.Lock()
	if r.matrices == nil {
		r.matrices = make(map[string]CapabilityMatrix)
	}
	r.matrices[id] = matrix
	r.mu.Unlock()
	return nil
}

// Registry is the runtime adapter registry. These methods let callers query
// the same matrix the adapter itself reports rather than maintaining a second
// runtime table.
func (r *Registry) CapabilityMatrix(providerID string) (CapabilityMatrix, bool) {
	adapter, ok := r.Get(providerID)
	if !ok {
		return CapabilityMatrix{}, false
	}
	return adapter.CapabilityMatrix(), true
}

// Supports reports whether the registered runtime adapter declares capability.
func (r *Registry) Supports(providerID, capability string) bool {
	adapter, ok := r.Get(providerID)
	return ok && adapter.Supports(capability)
}

// ValidateCapabilities verifies every registered runtime adapter against its
// descriptor and actual optional slots.
func (r *Registry) ValidateCapabilities() error {
	for _, id := range r.IDs() {
		adapter, ok := r.Get(id)
		if !ok {
			continue
		}
		if err := ValidateAdapterCapabilities(adapter); err != nil {
			return err
		}
	}
	return nil
}
