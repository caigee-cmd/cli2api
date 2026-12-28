// Package ir is the single intermediate representation for gateway requests (D1/D4).
package ir

import "encoding/json"

// Presence tracks whether the client sent a field (vs omitting it).
type Presence struct {
	MaxTokens       bool
	MaxCompletion   bool
	MaxInputTokens  bool
	Temperature     bool
	TopP            bool
	ReasoningEffort bool
	ToolChoice      bool
	Stream          bool
}

// Opt is an optional scalar: Present means the client set it (including null/zero).
type Opt[T any] struct {
	Present bool
	Value   T
}

// Set marks the option present.
func (o *Opt[T]) Set(v T) {
	o.Present = true
	o.Value = v
}

// ClientParams are the only allowed outbound chat parameters (D4). Catalog
// ads must not flow into builders.
type ClientParams struct {
	Model                 string
	Messages              json.RawMessage
	Stream                Opt[bool]
	MaxTokens             Opt[json.RawMessage]
	MaxCompletionTokens   Opt[json.RawMessage]
	MaxInputTokens        Opt[json.RawMessage]
	Temperature           Opt[json.RawMessage]
	TopP                  Opt[json.RawMessage]
	TopK                  Opt[json.RawMessage]
	Stop                  Opt[json.RawMessage]
	Tools                 Opt[json.RawMessage]
	ToolChoice            Opt[json.RawMessage]
	ReasoningEffort       Opt[string]
	ReasoningBudgetTokens Opt[json.RawMessage]
	ResponseFormat        Opt[json.RawMessage]
	ParallelToolCalls     Opt[bool]
	Presence              Presence
}

// VendorExtras holds provider-private keys that Identity/Raw must preserve.
type VendorExtras map[string]json.RawMessage

// Request is the IR after ingress decode.
type Request struct {
	Protocol string // chat | messages | responses
	Params   ClientParams
	Extras   VendorExtras
	RawBody  json.RawMessage // original bytes for Identity/Raw tiers
}
