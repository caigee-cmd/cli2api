package translate

// Cross-protocol mapping for chat ↔ anthropic ↔ responses.
//
// Same-dialect traffic uses Native* passthrough (see providers.Adapter).
// Cross-dialect traffic must take ONE hop: upstream wire → client entry wire.
// Do not convert upstream → OpenAI chat deltas → client dialect (double hop).
//
// Stream converters:
//   - Anthropic SSE → OpenAI chat: AnthropicSSEToOpenAIChat (this package)
//   - OpenAI chat → Anthropic SSE: gateway RelayAnthropicStream (primary path)
//   - OpenAI chat → Responses SSE: gateway RelayResponsesStream
//   - Responses / Anthropic → OpenAI chat: RelayUpstreamStream
//
// Remaining gaps (still may double-hop via OpenAI chat deltas):
//   - Anthropic client ← Responses upstream: ResponsesSSEToAnthropicSSE
//   - Responses client ← Anthropic upstream: AnthropicSSEToResponsesSSE
//   - Responses ↔ proprietary (cosy/solo/private) beyond rebuild

// StreamHop names the single conversion a cross-protocol stream should use.
type StreamHop string

const (
	StreamHopPassthrough          StreamHop = "passthrough"
	StreamHopOpenAIToAnthropic    StreamHop = "openai_to_anthropic"
	StreamHopAnthropicToOpenAI    StreamHop = "anthropic_to_openai"
	StreamHopOpenAIToResponses    StreamHop = "openai_to_responses"
	StreamHopResponsesToOpenAI    StreamHop = "responses_to_openai"
	StreamHopResponsesToAnthropic StreamHop = "responses_to_anthropic"
	StreamHopAnthropicToResponses StreamHop = "anthropic_to_responses"
	StreamHopViaOpenAI            StreamHop = "via_openai_chat" // documented gap / fallback
)

// SelectStreamHop picks the converter for one client entry × upstream SSE dialect.
// upstream empty means OpenAI chat-completions deltas (the historical default).
func SelectStreamHop(clientProtocol string, upstream UpstreamProtocol) StreamHop {
	if clientProtocol == "" {
		clientProtocol = ClientProtocolChat
	}
	if upstream == "" {
		upstream = UpstreamOpenAI
	}
	switch clientProtocol {
	case ClientProtocolAnthropic:
		switch upstream {
		case UpstreamAnthropic:
			return StreamHopPassthrough
		case UpstreamOpenAI:
			return StreamHopOpenAIToAnthropic
		case UpstreamResponses:
			return StreamHopResponsesToAnthropic
		default:
			return StreamHopViaOpenAI
		}
	case ClientProtocolResponses:
		switch upstream {
		case UpstreamResponses:
			return StreamHopPassthrough
		case UpstreamOpenAI:
			return StreamHopOpenAIToResponses
		case UpstreamAnthropic:
			return StreamHopAnthropicToResponses
		default:
			return StreamHopViaOpenAI
		}
	default: // chat completions
		switch upstream {
		case UpstreamOpenAI:
			return StreamHopPassthrough
		case UpstreamAnthropic:
			return StreamHopAnthropicToOpenAI
		case UpstreamResponses:
			return StreamHopResponsesToOpenAI
		default:
			return StreamHopViaOpenAI
		}
	}
}

// RequestFieldDrop lists a request field that cannot survive a protocol hop.
type RequestFieldDrop struct {
	Field  string
	From   string // client or ChatRequest shape
	To     UpstreamProtocol
	Reason string
}

// StreamFieldDrop lists a stream/event field that cannot survive a protocol hop.
type StreamFieldDrop struct {
	Field  string
	From   UpstreamProtocol
	To     string // client protocol
	Reason string
}

// anthropicToChatRequestDrops documents Anthropic-only request fields lost when
// translating Messages into ChatRequest (and thus into OpenAI/Responses rebuilds).
// Same-package / doc table only — not part of the public translate surface.
func anthropicToChatRequestDrops() []RequestFieldDrop {
	return []RequestFieldDrop{
		{Field: "cache_control", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "OpenAI chat has no Anthropic cache_control breakpoints"},
		{Field: "top_k", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "OpenAI chat rejects top_k"},
		{Field: "thinking.signature / redacted_thinking", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "OpenAI has no signed thinking envelope; rectifier strips for plain OpenAI"},
		{Field: "server_tool_use / mcp / web_search blocks", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "degrade to text markers in ChatRequest"},
		{Field: "document blocks (non-file)", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "text documents flatten; PDF may become file part"},
		{Field: "metadata / unknown top-level", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "ChatRequest is a typed subset"},
	}
}

// anthropicToOpenAIStreamDrops documents Anthropic SSE fields lost on the
// single-hop Anthropic → OpenAI chat conversion.
// Same-package / doc table only — not part of the public translate surface.
func anthropicToOpenAIStreamDrops() []StreamFieldDrop {
	return []StreamFieldDrop{
		{Field: "signature_delta", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "OpenAI deltas have no thinking signature channel"},
		{Field: "content_block index semantics", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "OpenAI uses choice.delta; block indices are not preserved"},
		{Field: "message.id / stop_sequence", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "OpenAI chunk id is synthetic; stop_sequence unused"},
		{Field: "cache_creation_input_tokens detail", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "folded into prompt_tokens_details when possible; write-side may drop"},
	}
}

// mapAnthropicStopToOpenAI converts an Anthropic stop_reason to an OpenAI
// finish_reason. Unknown values become "stop". Same-package helper — gateway
// uses MapOpenAIFinishToAnthropic the other direction.
func mapAnthropicStopToOpenAI(reason string) string {
	return upstreamAnthropicStop(reason)
}

// MapOpenAIFinishToAnthropic converts an OpenAI finish_reason to an Anthropic
// stop_reason. toolCalls forces tool_use even when finish_reason is stop.
func MapOpenAIFinishToAnthropic(finishReason string, hasToolCalls bool) string {
	if hasToolCalls || finishReason == "tool_calls" {
		return "tool_use"
	}
	switch finishReason {
	case "length":
		return "max_tokens"
	case "content_filter":
		return "refusal"
	default:
		return "end_turn"
	}
}
