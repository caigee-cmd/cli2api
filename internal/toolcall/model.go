// Package toolcall defines the provider-neutral tool-call contract shared by
// request translation, provider adapters, routing and the three public
// protocol renderers.
//
// The package deliberately does not import translate or any provider package.
// It owns validation and stream assembly; adapters own wire dialects.
package toolcall

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Protocol is one public request dialect. It scopes fallback call indexes and
// selectors, but never tool identity.
type Protocol string

const (
	ProtocolChat      Protocol = "chat"
	ProtocolMessages  Protocol = "messages"
	ProtocolResponses Protocol = "responses"
)

func NormalizeProtocol(value string) Protocol {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "messages", "anthropic", "anthropic_messages":
		return ProtocolMessages
	case "responses", "openai_responses", "native_responses":
		return ProtocolResponses
	default:
		return ProtocolChat
	}
}

// Dialect names the wire shape a provider adapter speaks.
type Dialect string

const (
	DialectOpenAIChat    Dialect = "openai_chat"
	DialectAnthropic     Dialect = "anthropic_messages"
	DialectResponses     Dialect = "openai_responses"
	DialectPromptedTools Dialect = "prompted_tools"
)

// ExecutionLevel records how strongly a provider can enforce a tool request.
// Native is a real upstream constraint; Validated is a prompt plus a
// post-response check; Prompted has no enforceable selector.
type ExecutionLevel string

const (
	ExecutionNative    ExecutionLevel = "native"
	ExecutionValidated ExecutionLevel = "validated"
	ExecutionPrompted  ExecutionLevel = "prompted"
	ExecutionNone      ExecutionLevel = "none"
)

// ChoiceMode is the canonical tool_choice state. Unspecified is distinct from
// auto: a missing selector must not be rewritten into an explicit one.
type ChoiceMode string

const (
	ChoiceUnspecified ChoiceMode = "unspecified"
	ChoiceNone        ChoiceMode = "none"
	ChoiceAuto        ChoiceMode = "auto"
	ChoiceRequired    ChoiceMode = "required"
	ChoiceNamed       ChoiceMode = "named"
)

// RepairMode makes historical argument repair explicit. Preserve keeps the raw
// bytes and reports invalid; SafeRepair only removes clearly unfinished syntax
// and never pads a truncated value; Reject returns an invalid-call error.
type RepairMode string

const (
	RepairPreserve RepairMode = "preserve"
	RepairSafe     RepairMode = "safe-repair"
	RepairReject   RepairMode = "reject"
)

// SchemaMode controls whether a request requires strict object schemas.
type SchemaMode string

const (
	SchemaRelaxed SchemaMode = "relaxed"
	SchemaStrict  SchemaMode = "strict"
)

// Spec is one declared tool. Name is the upstream wire name; Namespace and
// OriginalName preserve the protocol identity separately so a flat name can
// round-trip without guessing from underscores.
type Spec struct {
	Name         string          `json:"name"`
	OriginalName string          `json:"original_name,omitempty"`
	Namespace    string          `json:"namespace,omitempty"`
	Description  string          `json:"description,omitempty"`
	Parameters   json.RawMessage `json:"parameters,omitempty"`
	Strict       bool            `json:"strict,omitempty"`
	Custom       bool            `json:"custom,omitempty"`
	Source       Protocol        `json:"source,omitempty"`
}

// Choice is a parsed tool_choice. Name is only set for ChoiceNamed.
type Choice struct {
	Mode ChoiceMode `json:"mode"`
	Name string     `json:"name,omitempty"`
}

// Policy carries request-level call constraints.
type Policy struct {
	Parallel     *bool      `json:"parallel,omitempty"`
	MaxCalls     int        `json:"max_calls,omitempty"`
	Schema       SchemaMode `json:"schema"`
	Repair       RepairMode `json:"repair"`
	NativeStrict bool       `json:"native_strict,omitempty"`
}

// Request is the canonical tool declaration for one provider attempt.
type Request struct {
	Protocol    Protocol `json:"protocol"`
	Specs       []Spec   `json:"specs"`
	Choice      Choice   `json:"choice"`
	Policy      Policy   `json:"policy"`
	Diagnostics []string `json:"diagnostics,omitempty"`
}

func (r Request) HasTools() bool { return len(r.Specs) > 0 }

func (r Request) SpecByName(name string) (Spec, bool) {
	name = strings.TrimSpace(name)
	for _, spec := range r.Specs {
		if spec.Name == name {
			return spec, true
		}
	}
	return Spec{}, false
}

func (r Request) Names() []string {
	names := make([]string, 0, len(r.Specs))
	for _, spec := range r.Specs {
		names = append(names, spec.Name)
	}
	return names
}

// CallStatus is the lifecycle of one tool call.
type CallStatus string

const (
	CallStarted   CallStatus = "started"
	CallCompleted CallStatus = "completed"
	CallInvalid   CallStatus = "invalid"
	CallFailed    CallStatus = "failed"
	CallTruncated CallStatus = "truncated"
)

// Call is one ordered tool invocation. ArgumentsRaw is the exact concatenated
// provider byte stream; Arguments is the validated object for the renderer.
type Call struct {
	Index        int             `json:"index"`
	InternalID   string          `json:"internal_id"`
	ProviderID   string          `json:"provider_id,omitempty"`
	Name         string          `json:"name"`
	Namespace    string          `json:"namespace,omitempty"`
	OriginalName string          `json:"original_name,omitempty"`
	ArgumentsRaw string          `json:"arguments_raw"`
	Arguments    json.RawMessage `json:"arguments,omitempty"`
	Status       CallStatus      `json:"status"`
	Repaired     bool            `json:"repaired,omitempty"`
	Error        string          `json:"error,omitempty"`
	// Note carries a non-fatal contract diagnostic for an otherwise deliverable
	// call: an undeclared tool name, a schema mismatch, or a declaration/type
	// disagreement. It never invalidates the turn; the client owns the tool
	// executor and returns the recoverable tool_result itself.
	Note   string `json:"note,omitempty"`
	Sealed bool   `json:"sealed,omitempty"`
}

// EventKind is one canonical stream event.
type EventKind string

const (
	EventTextDelta      EventKind = "text_delta"
	EventReasoningDelta EventKind = "reasoning_delta"
	EventCallStarted    EventKind = "tool_call_started"
	EventCallArguments  EventKind = "tool_arguments_delta"
	EventCallSealed     EventKind = "tool_call_sealed"
	EventTurnFailed     EventKind = "turn_failed"
)

// Event is a renderer-facing delta. Call is a snapshot copy; renderers must
// treat it as read-only.
type Event struct {
	Kind   EventKind `json:"kind"`
	Text   string    `json:"text,omitempty"`
	Call   *Call     `json:"call,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// TurnStatus is the mutually exclusive terminal state of one upstream turn.
type TurnStatus string

const (
	TurnCompleted TurnStatus = "completed"
	TurnToolCalls TurnStatus = "tool_calls"
	TurnTruncated TurnStatus = "truncated"
	TurnInvalid   TurnStatus = "invalid"
	TurnFailed    TurnStatus = "failed"
	TurnCanceled  TurnStatus = "canceled"
)

// TurnResult is the normalized assistant turn. UpstreamTerminal and
// DownstreamDelivered are deliberately separate facts.
type TurnResult struct {
	Protocol            Protocol   `json:"protocol"`
	Text                string     `json:"text"`
	Reasoning           string     `json:"reasoning"`
	Calls               []Call     `json:"calls,omitempty"`
	FinishReason        string     `json:"finish_reason,omitempty"`
	Status              TurnStatus `json:"status"`
	Error               string     `json:"error,omitempty"`
	UpstreamTerminal    string     `json:"upstream_terminal,omitempty"`
	DownstreamDelivered bool       `json:"downstream_delivered,omitempty"`
	// Diagnostics collects non-fatal contract observations (choice, parallel,
	// max-call, undeclared-name or schema mismatches). They do not fail the turn.
	Diagnostics []string `json:"diagnostics,omitempty"`
}

func (r TurnResult) HasCalls() bool { return len(r.Calls) > 0 }

// Validate checks the canonical invariants every renderer relies on.
func (r TurnResult) Validate() error {
	if r.Status == "" {
		return fmt.Errorf("turn status required")
	}
	if r.Status == TurnCompleted || r.Status == TurnToolCalls {
		if r.UpstreamTerminal != "done" {
			return fmt.Errorf("successful turn requires upstream terminal done, got %q", r.UpstreamTerminal)
		}
	}
	for index, call := range r.Calls {
		if strings.TrimSpace(call.Name) == "" {
			return fmt.Errorf("tool call %d has no name", index)
		}
		if call.Status == CallInvalid || call.Status == CallFailed || call.Status == CallTruncated {
			return fmt.Errorf("tool call %d is %s: %s", index, call.Status, call.Error)
		}
	}
	return nil
}
