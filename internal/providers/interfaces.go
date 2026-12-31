package providers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

// ErrOverageUnavailable means this account cannot read or change the upstream
// overage switch, for example a plan that is not overage-capable or a
// credential that has no profile to name in the request.
var ErrOverageUnavailable = errors.New("overage switch unavailable")

// ErrUnsupported is returned by capability interfaces a provider does not
// implement. Callers must treat nil adapters as missing registrations, not as
// implicit support.
var ErrUnsupported = errors.New("provider capability unsupported")

// UpstreamDialect names the wire the adapter speaks when sending chat.
// Executor uses it with NativeEntries to decide native passthrough vs translate
// vs proprietary rebuild (LiteLLM/NewAPI-style same-dialect prefer).
type UpstreamDialect string

const (
	DialectOpenAIChat        UpstreamDialect = "openai_chat"
	DialectAnthropicMessages UpstreamDialect = "anthropic_messages"
	DialectOpenAIResponses   UpstreamDialect = "openai_responses"
	DialectGeminiNative      UpstreamDialect = "gemini_native"
	DialectCOSY              UpstreamDialect = "cosy"
	DialectSolo              UpstreamDialect = "solo"
	DialectPrivate           UpstreamDialect = "private"
)

// UpstreamRoute is one concrete upstream wire + model candidate resolved for
// a single account attempt. Dynamic providers (Custom multi-protocol) return
// an ordered candidate list; static adapters resolve to their Dialect().
type UpstreamRoute struct {
	Dialect UpstreamDialect
	Model   string
}

// UpstreamRouteResolver is the optional per-attempt route resolver. It is
// consulted for every selected account so a retry never reuses the previous
// account's dialect or model mapping.
type UpstreamRouteResolver interface {
	ResolveUpstreamRoutes(
		ctx context.Context,
		accountID string,
		region string,
		model string,
		clientProtocol string,
	) ([]UpstreamRoute, error)
}

// NativeEntry is a public client protocol the adapter can relay without
// rebuilding through ChatRequest.
type NativeEntry string

const (
	NativeEntryChat      NativeEntry = "chat"
	NativeEntryMessages  NativeEntry = "messages"
	NativeEntryResponses NativeEntry = "responses"
)

// ErrFirstByteTimeout is returned by streaming chat adapters when the upstream
// did not send the response head (headers + first byte) within the TTFB
// deadline. The executor classifies it as upstream_unavailable with failover so
// the next eligible account is tried, instead of hanging on a stuck upstream.
// It must not be wrapped with context.DeadlineExceeded, or the executor would
// re-classify it as a client cancellation and skip failover.
var ErrFirstByteTimeout = errors.New("first byte timeout")

// ErrProbeIncomplete means a readiness check did not finish. Refresh must
// leave the stored account status alone: a timeout is not evidence that the
// session is usable, and it must not clear login_required.
var ErrProbeIncomplete = errors.New("probe did not finish")

// ReasoningWire describes the provider's outbound field shape for a resolved
// reasoning level. It is provider-local capability metadata; gateway code and
// routing decisions must not depend on it.
type ReasoningWire string

const (
	ReasoningWireUnspecified ReasoningWire = ""
	ReasoningWireNested      ReasoningWire = "nested_effort"
	ReasoningWireFlatEffort  ReasoningWire = "flat_effort"
	ReasoningWireThinking    ReasoningWire = "thinking"
)

type ModelCapabilities struct {
	ContextWindow    int `json:"context_window,omitempty"`
	ContextWindowMax int `json:"context_window_max,omitempty"`
	MaxOutput        int `json:"max_output_tokens,omitempty"`
	PromptMaxTokens  int `json:"prompt_max_tokens,omitempty"`
	// MaxMode tiers: when a model declares a second (Max/Max-mode) tier, these
	// carry the Max-tier prompt/output ceilings so the console can show the
	// value that matches the max-mode toggle instead of the default tier.
	PromptMaxTokensMax int      `json:"prompt_max_tokens_max,omitempty"`
	MaxOutputMax       int      `json:"max_output_tokens_max,omitempty"`
	MaxMode            bool     `json:"max_mode,omitempty"`
	Tools              bool     `json:"tools"`
	Images             bool     `json:"images"`
	Reasoning          bool     `json:"reasoning"`
	ReasoningOptions   []string `json:"reasoning_options,omitempty"`
	// ReasoningOptionValues keeps the exact upstream spelling for display.
	// ReasoningOptions remains normalized for request clamping and routing.
	ReasoningOptionValues []string      `json:"reasoning_option_values,omitempty"`
	ReasoningDefault      string        `json:"reasoning_default,omitempty"`
	ReasoningType         string        `json:"reasoning_type,omitempty"`
	ReasoningWire         ReasoningWire `json:"reasoning_wire,omitempty"`
	CanDisableThinking    bool          `json:"can_disable_thinking,omitempty"`
}

type ModelInfo struct {
	NativeModel  string            `json:"native_model"`
	PublicModel  string            `json:"public_model"`
	DisplayName  string            `json:"display_name,omitempty"`
	Credits      string            `json:"credits,omitempty"`
	Free         bool              `json:"free,omitempty"`
	Capabilities ModelCapabilities `json:"capabilities"`
	// Scene is the provider-native scene/function a chat for this model must be
	// sent under. Empty means the provider has no scene split. Providers use it
	// to keep a model routed to the scene that actually serves it; it is
	// provider-internal and never a public API field.
	Scene string `json:"-"`
}

// CredentialCodec validates and stores provider credentials.
type CredentialCodec interface {
	Validate(payload []byte) error
}

// LoginSession describes one browser-login round for an account.
type LoginSession struct {
	AuthURL string `json:"auth_url"`
	State   string `json:"state,omitempty"`
}

// LoginSessionProvider starts and polls provider-native browser login.
type LoginSessionProvider interface {
	StartLogin(ctx context.Context, accountID string) (LoginSession, error)
	PollLogin(ctx context.Context, accountID string) (done bool, message string, err error)
}

// LoginCompleter accepts a provider callback URL copied from the browser
// when the automatic loopback redirect cannot reach this process.
type LoginCompleter interface {
	CompleteLogin(ctx context.Context, accountID, callbackURL string) error
}

// ChatOutcome is the provider-neutral non-stream result.
type ChatOutcome struct {
	Model            string
	Content          string
	Refusal          string
	Reasoning        string
	ToolCalls        json.RawMessage
	FinishReason     string
	PromptTokens     int
	CompletionTokens int
	CacheReadTokens  *int
	CacheWriteTokens *int
	UsageSource      string
	Credits          *float64
	// ReasoningLevel is the clamped reasoning level actually sent upstream,
	// empty when the provider did not include one in the payload.
	ReasoningLevel string
}

// ResolvedChat carries provider-side metadata for a stream request that the
// API layer may want to log alongside the relayed upstream response.
type ResolvedChat struct {
	// ReasoningLevel is the clamped reasoning level actually sent upstream,
	// empty when the provider did not include one in the payload.
	ReasoningLevel string
	// OutputTokenLimit is provided by adapters that report their wire limit.
	OutputTokenLimit *OutputTokenLimit
}

// ProviderChat executes chat for one account. Stream implementations return
// the raw upstream response for the API layer to relay.
type ProviderChat interface {
	ChatNonStream(ctx context.Context, accountID string, req translate.ChatRequest) (ChatOutcome, error)
	ChatStream(ctx context.Context, accountID string, req translate.ChatRequest) (*http.Response, ResolvedChat, error)
}

// StreamFormat names the SSE dialect a ProviderChat.ChatStream body speaks.
// Empty means OpenAI chat-completions deltas (the shared internal contract).
const (
	StreamFormatResponses = "responses"
	StreamFormatAnthropic = "anthropic"
)

// RequestOptions are the per-attempt execution decisions the executor makes
// for one picked account. They travel explicitly, never through ctx, and are
// recomputed for every failover attempt.
type RequestOptions struct {
	// Model is the upstream model id resolved for this account (its catalog
	// spelling), not the public id the client sent.
	Model string
	// Dialect is the per-attempt upstream wire chosen by the route resolver.
	// Empty keeps the adapter's static Dialect() behavior.
	Dialect UpstreamDialect
}

// NativeChatStreamer is the optional native OpenAI chat-completions capability.
// An adapter implements it only when its upstream speaks the same wire dialect
// and can build the upstream request from the client's original chat body, so
// unknown members, item order, and tool/reasoning replay survive. The returned
// body is always an OpenAI chat-completions SSE stream. A request that cannot
// be served natively (for example a custom account whose upstream protocol is
// Anthropic or Responses) returns ErrUnsupported so the executor falls back to
// ChatStream.
type NativeChatStreamer interface {
	ChatStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options RequestOptions) (*http.Response, ResolvedChat, error)
}

// NativeChatNonStreamer is the optional native OpenAI chat-completions
// non-streaming capability. It returns the upstream's own chat.completion JSON
// so fields the internal ChatOutcome does not model (logprobs, service_tier,
// provider-specific usage members, unknown choice members) survive. Adapters
// without it use ChatNonStream and rebuild the response.
type NativeChatNonStreamer interface {
	ChatNonStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options RequestOptions) (json.RawMessage, ResolvedChat, error)
}

// NativeResponsesStreamer is the optional native OpenAI Responses capability.
// An adapter implements it only when its upstream speaks Responses and it can
// build the upstream request from the client's original Responses body, so
// item identity, reasoning replay, and unknown members survive. The returned
// body is always an upstream Responses SSE stream; a non-stream client call
// collects it. Adapters without it serve /v1/responses through ChatStream /
// ChatNonStream and the shared chat form.
type NativeResponsesStreamer interface {
	ResponsesStream(ctx context.Context, accountID string, req *translate.NativeResponsesRequest, options RequestOptions) (*http.Response, ResolvedChat, error)
}

// NativeAnthropicStreamer is the optional native Anthropic Messages capability.
// An adapter implements it only when its upstream speaks the Anthropic
// wire dialect and can build the upstream request from the client's original
// /v1/messages body. The returned body is an Anthropic SSE stream. A request
// that cannot be served natively returns ErrUnsupported so the executor falls
// back to ChatStream and the shared translation path.
type NativeAnthropicStreamer interface {
	MessagesStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options RequestOptions) (*http.Response, ResolvedChat, error)
}

// NativeAnthropicNonStreamer is the optional non-streaming Anthropic Messages
// capability. It returns the upstream's Anthropic JSON message unchanged
// (apart from portable tool names) so /v1/messages does not have to rebuild it
// from ChatOutcome. Adapters without it use ChatNonStream.
type NativeAnthropicNonStreamer interface {
	MessagesNonStreamRaw(ctx context.Context, accountID string, raw json.RawMessage, req translate.ChatRequest, options RequestOptions) (json.RawMessage, ResolvedChat, error)
}

// AccountNativeGate lets a multi-protocol adapter narrow native passthrough to
// the accounts whose credential actually speaks that wire. Adapter-level native
// slots (NativeAnthropic, NativeResponses) describe the provider surface, while
// adapters like custom pin one protocol per account and return ErrUnsupported
// from the slot for accounts on another wire. Route hints ask the gate first so
// an account on a different wire takes the translated chat path instead of a
// native-only path that can only fail.
type AccountNativeGate interface {
	SupportsNativeEntry(ctx context.Context, accountID string, entry NativeEntry, model string) bool
}

// ModelCatalogProvider lists models an account can currently serve.
type ModelCatalogProvider interface {
	Models(ctx context.Context, accountID string) ([]ModelInfo, error)
}

// ErrorClassifier maps provider errors to the internal taxonomy.
type ErrorClassifier interface {
	Classify(status int, body string) ClassifiedError
}

type ClassifiedError struct {
	Kind    string `json:"kind"`
	Status  int    `json:"status"`
	Message string `json:"message"`
}

// ImportExporter validates and exports provider-specific credential JSON.
type ImportExporter interface {
	ValidateImport(payload []byte) error
	Export(ctx context.Context, accountID string) (map[string]any, error)
}

// AccountHealth is the provider-neutral readiness snapshot for in-process
// accounts that have no child-process /health endpoint.
type AccountHealth struct {
	Ready     bool
	Hot       bool
	UID       string
	InFlight  int
	LastError string
}

// QuotaWindow is one provider-native usage period. Console cards may render
// each window; routing still uses the tighter top-level QuotaInfo values.
type QuotaWindow struct {
	ID         string
	Label      string
	Used       float64
	Total      float64
	Remaining  float64
	Percentage float64
	Unit       string
	ResetAt    string
	Exceeded   bool
}

// QuotaPackage is one upstream credit/resource pack with its own expiry.
// EndsAt is a Unix second; EndTime is the provider-native wall-clock string.
type QuotaPackage struct {
	Remain float64
	Used   float64
	Size   float64
	Unit   string
	// Scope follows accounts.QuotaPackageScopeAccountFEFO; empty is unknown.
	Scope   string
	EndsAt  int64
	EndTime string
}

// QuotaInfo is account usage for the console and exhausted-account routing.
// Callers must treat probe readiness and quota independently; quota errors
// never flip Ready.
type QuotaInfo struct {
	// PeriodEndDate is a calendar date. ExpiringSoonCredits is an upstream
	// aggregate, which may be reported without any dated credit packages.
	PeriodEndDate       string
	ExpiringSoonCredits *float64
	Used                float64
	Total               float64
	Remaining           float64
	Percentage          float64
	Unit                string
	Exceeded            bool
	FetchedAt           string
	// RemainingReported marks that the upstream explicitly supplied a
	// remaining balance, including an explicit zero. False means remaining is
	// unknown rather than zero.
	RemainingReported bool
	Windows           []QuotaWindow
	// ProviderID identifies which adapter produced this info. Callers use it
	// to gate provider-specific fields (e.g. package expiry) instead of
	// trusting that every adapter populates them.
	ProviderID string
	// Plan is the upstream subscription tier, such as Codex plan_type "plus".
	// Empty means the provider did not report one.
	Plan string
	// ExpiresAt is the soonest package expiry (Unix seconds); 0 means the
	// provider did not report one. ExpiringRemain is the remaining amount that
	// expires at that time. Packages carries the per-pack expiry detail.
	ExpiresAt      int64
	ExpiringRemain float64
	Packages       []QuotaPackage
	// Overage is the upstream overage switch. Only providers that expose one
	// (Kiro) set it. Nil means the provider did not report a switch.
	Overage *OverageSnapshot
	// AddOn / ResourcePackage carry the Qoder credit-bucket breakdown so the
	// persisted snapshot keeps the same detail the browser/worker path shows.
	// They are only populated by providers that report these buckets (Qoder).
	HasAddOn                 bool
	AddOnUsed                float64
	AddOnTotal               float64
	AddOnRemaining           float64
	AddOnUnit                string
	AddOnAvailable           *bool
	HasResourcePackage       bool
	ResourcePackageUsed      float64
	ResourcePackageTotal     float64
	ResourcePackageRemaining float64
	ResourcePackageUnit      string
	ResourcePackageAvailable *bool
}

// OverageSnapshot is the upstream overage switch for one account.
// Status is ENABLED, DISABLED, or UNKNOWN. Capability is the provider's
// own token, such as OVERAGE_CAPABLE. Cap, Rate, and Current are the
// provider-native amounts (USD for Kiro).
type OverageSnapshot struct {
	Status     string
	Capability string
	Cap        float64
	Rate       float64
	Current    float64
	CheckedAt  string
}

// Capable is true when the provider did not say, or said the subscription
// can turn overages on. A known non-capable value keeps the switch off.
func (s OverageSnapshot) Capable() bool {
	capability := strings.ToUpper(strings.TrimSpace(s.Capability))
	return capability == "" || capability == "OVERAGE_CAPABLE"
}

// Spendable is the routing window for an enabled overage allowance.
// ok is false unless the switch is ENABLED and the cap is positive.
// Callers that also draw the credit meter must use this instead of a
// second parse, so the window and the snapshot cannot drift apart.
func (s OverageSnapshot) Spendable() (used, total, remaining, percentage float64, exceeded, ok bool) {
	if strings.ToUpper(strings.TrimSpace(s.Status)) != "ENABLED" || s.Cap <= 0 {
		return 0, 0, 0, 0, false, false
	}
	remaining = s.Cap - s.Current
	if remaining < 0 {
		remaining = 0
	}
	percentage = s.Current / s.Cap * 100
	if percentage > 100 {
		percentage = 100
	}
	exceeded = remaining <= 0
	return s.Current, s.Cap, remaining, percentage, exceeded, true
}

// AccountOverageController reads and sets the upstream overage switch.
type AccountOverageController interface {
	FetchOverage(ctx context.Context, accountID string) (OverageSnapshot, error)
	SetOverage(ctx context.Context, accountID string, enabled bool) (OverageSnapshot, error)
	// CanSetOverage reports whether this login can name a profile on the
	// write. An API key cannot. The answer must not call upstream.
	CanSetOverage(ctx context.Context, accountID string) bool
}

// AccountProber refreshes provider-native readiness and optional display quota.
type AccountProber interface {
	Probe(ctx context.Context, accountID string) (AccountHealth, error)
	Quota(ctx context.Context, accountID string) (*QuotaInfo, error)
}

// AccountQuotaCapability is implemented by adapters that can prove whether a
// provider has a real quota/balance surface. Adapters that omit it are treated
// as quota-capable; a nil Quota response still means "unknown", never a fake
// zero balance.
type AccountQuotaCapability interface {
	QuotaSupported() bool
}

func QuotaSupported(prober AccountProber) bool {
	if prober == nil {
		return false
	}
	if capability, ok := prober.(AccountQuotaCapability); ok {
		return capability.QuotaSupported()
	}
	return true
}

// Error is the in-process adapter error the executor classifies for
// cooldown and failover. Kind must be an accounts taxonomy value.
type Error struct {
	Kind       string
	Status     int
	Message    string
	Code       string
	Type       string
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Kind
}

// Adapter bundles the optional capability interfaces. Every field may be nil;
// use Supports() before calling so unsupported paths fail explicitly.
type Adapter struct {
	ID            string
	Credential    CredentialCodec
	Login         LoginSessionProvider
	Chat          ProviderChat
	Models        ModelCatalogProvider
	Classifier    ErrorClassifier
	ImportExport  ImportExporter
	Prober        AccountProber
	Checkin       AccountCheckiner
	CheckinStatus AccountCheckinStatusReader
	StudentCredit AccountStudentCreditClaimer
	Overage       AccountOverageController
	// Worker is the optional seam for providers that spawn a per-account
	// legacy child-process worker (Qoder native-v1 accounts). Nil for
	// in-process providers.
	Worker WorkerRuntime
	// StreamFormat declares the SSE dialect ChatStream returns (see
	// StreamFormat* constants). Empty means chat-completions deltas.
	StreamFormat string
	// LocalUsageEstimate marks an adapter whose OpenAI SSE usage frames may
	// contain locally estimated counts. Frames that omit source stay sourceless
	// instead of being labeled upstream; stated upstream counts should carry an
	// explicit source.
	LocalUsageEstimate bool
	// UpstreamDialect is the wire this adapter speaks. Empty defaults to
	// DialectPrivate (always rebuild via ChatRequest).
	UpstreamDialect UpstreamDialect
	// RouteResolver optionally resolves a concrete route per account attempt.
	// Nil keeps static UpstreamDialect behavior.
	RouteResolver UpstreamRouteResolver
	// NativeEntries lists client entries this adapter can passthrough when the
	// corresponding Native* slot is set. Empty means derive from which Native*
	// fields are non-nil.
	NativeEntries []NativeEntry
	// NativeResponses is the optional native Responses capability. When set,
	// /v1/responses requests routed to this adapter skip the chat form.
	NativeResponses NativeResponsesStreamer
	// NativeChat is the optional native chat-completions capability. When set,
	// /v1/chat/completions requests whose body can be relayed by this adapter
	// skip the ChatRequest rebuild.
	NativeChat NativeChatStreamer
	// NativeChatNonStream is the optional native non-streaming chat capability.
	// When set, a stream=false request keeps the upstream chat.completion body
	// instead of rebuilding it from ChatOutcome.
	NativeChatNonStream NativeChatNonStreamer
	// NativeAnthropic is the optional native Anthropic Messages capability.
	// When set, /v1/messages requests whose body can be relayed by this adapter
	// skip the ChatRequest rebuild and the OpenAI-compatible relay.
	NativeAnthropic NativeAnthropicStreamer
	// NativeAnthropicNonStream is the optional native non-streaming Messages
	// capability. When set, /v1/messages with stream=false returns the upstream
	// Anthropic message JSON instead of rebuilding it from ChatOutcome.
	NativeAnthropicNonStream NativeAnthropicNonStreamer
	// Embeddings is the optional provider-neutral embeddings capability. A nil
	// slot means the adapter does not support /v1/embeddings; callers must not
	// infer support from Chat or from a model catalog entry.
	Embeddings EmbeddingsProvider
	// Gemini is the optional provider-neutral Gemini generateContent capability.
	// A nil slot means the adapter does not support Gemini routes.
	Gemini GeminiProvider
	// DeclaredCapabilities is used only for unregistered adapters (tests or
	// custom extensions). Registered adapters derive feature flags from their
	// ProviderDescriptor; protocol bits are always constrained by real slots.
	DeclaredCapabilities CapabilityMatrix
}

// Dialect returns the upstream wire, defaulting to private when unset.
func (a Adapter) Dialect() UpstreamDialect {
	if a.UpstreamDialect == "" {
		return DialectPrivate
	}
	return a.UpstreamDialect
}

// DefaultStreamUsageSource is the source label for an OpenAI SSE usage frame
// that carries token accounting but omits source. Locally estimating adapters
// keep it empty so estimated counts retain their sourceless semantics.
func (a Adapter) DefaultStreamUsageSource() string {
	if a.LocalUsageEstimate {
		return ""
	}
	return "upstream"
}

// AllowsNativeEntry reports whether this adapter may passthrough the given
// client entry. When NativeEntries is empty, capability is inferred from the
// Native* slots.
func (a Adapter) AllowsNativeEntry(entry NativeEntry) bool {
	if len(a.NativeEntries) > 0 {
		for _, item := range a.NativeEntries {
			if item == entry {
				return true
			}
		}
		return false
	}
	switch entry {
	case NativeEntryChat:
		return a.NativeChat != nil || a.NativeChatNonStream != nil
	case NativeEntryMessages:
		return a.NativeAnthropic != nil || a.NativeAnthropicNonStream != nil
	case NativeEntryResponses:
		return a.NativeResponses != nil
	default:
		return false
	}
}

// PreferNativeChat is true when the client chat entry should use NativeChat
// rather than ChatRequest rebuild: upstream is OpenAI chat and the adapter
// declares chat passthrough.
func (a Adapter) PreferNativeChat() bool {
	return a.Dialect() == DialectOpenAIChat && a.AllowsNativeEntry(NativeEntryChat) && a.NativeChat != nil
}

// PreferNativeChatNonStream mirrors PreferNativeChat for stream=false.
func (a Adapter) PreferNativeChatNonStream() bool {
	return a.Dialect() == DialectOpenAIChat && a.AllowsNativeEntry(NativeEntryChat) && a.NativeChatNonStream != nil
}

// PreferNativeAnthropic is true when /v1/messages should use NativeAnthropic.
func (a Adapter) PreferNativeAnthropic() bool {
	return a.Dialect() == DialectAnthropicMessages && a.AllowsNativeEntry(NativeEntryMessages) &&
		(a.NativeAnthropic != nil || a.NativeAnthropicNonStream != nil)
}

// PreferNativeResponses is true when /v1/responses should use NativeResponses.
func (a Adapter) PreferNativeResponses() bool {
	return a.Dialect() == DialectOpenAIResponses && a.AllowsNativeEntry(NativeEntryResponses) && a.NativeResponses != nil
}

// IsProprietaryRebuild is true when the upstream is not an OpenAI/Anthropic
// public dialect and must rebuild from ChatRequest (COSY, Solo, private).
func (a Adapter) IsProprietaryRebuild() bool {
	switch a.Dialect() {
	case DialectOpenAIChat, DialectAnthropicMessages, DialectOpenAIResponses:
		return false
	default:
		return true
	}
}

func (a Adapter) Supports(capability string) bool {
	switch normalizeCapabilityName(capability) {
	case "credential":
		return a.Credential != nil
	case "login":
		return a.Login != nil
	case "classifier":
		return a.Classifier != nil
	case "import_export":
		return a.ImportExport != nil
	case "prober":
		return a.Prober != nil
	case "checkin":
		return a.Checkin != nil
	case "checkin_status":
		return a.CheckinStatus != nil
	case "student_credit":
		return a.StudentCredit != nil
	case "overage":
		return a.Overage != nil
	case "native_responses":
		return a.NativeResponses != nil
	case "native_chat":
		return a.NativeChat != nil
	case "native_chat_non_stream":
		return a.NativeChatNonStream != nil
	case "native_anthropic":
		return a.NativeAnthropic != nil
	case "native_anthropic_non_stream":
		return a.NativeAnthropicNonStream != nil
	case "chat", "chat_completions", "chat_completion",
		"messages", "message", "anthropic", "anthropic_messages",
		"responses", "response", "openai_responses",
		"embeddings", "embedding",
		"gemini", "gemini_generate_content", "gemini_stream_generate_content",
		"generate_content", "stream_generate_content",
		"audio", "audio_input", "audio_output",
		"video", "video_input", "video_output",
		"stream", "streaming",
		"models", "model", "model_catalog",
		"tools", "tool", "reasoning", "reason",
		"multimodal", "image", "images", "vision",
		"usage", "token_usage":
		return a.CapabilityMatrix().Supports(capability)
	default:
		return false
	}
}

// CredentialImport prepares a canonical payload without persistence. Ready controls
// whether an imported account may be enabled immediately.
type CredentialImport struct {
	Payload []byte
	Ready   bool
	// Region overrides the operator's region when the credential itself names a
	// data plane. Empty keeps the region from the import request.
	Region string
	// Name is a display label read from the credential (email, nickname). Empty
	// keeps the name from the import request.
	Name string
}
type CredentialImporter interface {
	Format() string
	PrepareImport([]byte) (CredentialImport, error)
}

// CredentialBatchExpander unwraps a multi-account credential package into
// one raw credential JSON per account. Importers that only accept a single
// payload do not implement this interface. Control prepares and persists
// each chunk independently so invalid entries can fail without blocking
// the rest of the package.
type CredentialBatchExpander interface {
	SplitImport([]byte) ([][]byte, error)
}

// AdminRequest/Response carry worker protocol data, never a public HTTP writer.
type AdminRequest struct {
	AccountID, Action, Method, ContentType string
	Body                                   []byte
}
type AdminResponse struct {
	Status int
	Header map[string][]string
	Body   []byte
}
type ActionError struct {
	Code string
	Err  error
}

func (e *ActionError) Error() string { return e.Err.Error() }
func (e *ActionError) Unwrap() error { return e.Err }
