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
//   - Anthropic client ← Responses upstream
//   - Responses client ← Anthropic upstream
//   - Responses ↔ proprietary (cosy/solo/private) beyond rebuild

// StreamHop names the single conversion a cross-protocol stream should use.
type StreamHop string

const (
	StreamHopPassthrough       StreamHop = "passthrough"
	StreamHopOpenAIToAnthropic StreamHop = "openai_to_anthropic"
	StreamHopAnthropicToOpenAI StreamHop = "anthropic_to_openai"
	StreamHopOpenAIToResponses StreamHop = "openai_to_responses"
	StreamHopResponsesToOpenAI StreamHop = "responses_to_openai"
	StreamHopViaOpenAI         StreamHop = "via_openai_chat" // documented gap / fallback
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
		default:
			return StreamHopViaOpenAI
		}
	case ClientProtocolResponses:
		switch upstream {
		case UpstreamResponses:
			return StreamHopPassthrough
		case UpstreamOpenAI:
			return StreamHopOpenAIToResponses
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

// ChatToAnthropicRequestDrops documents ChatRequest / OpenAI fields dropped when
// building an Anthropic Messages upstream body.
func ChatToAnthropicRequestDrops() []RequestFieldDrop {
	return []RequestFieldDrop{
		{Field: "logprobs", From: ClientProtocolChat, To: UpstreamAnthropic, Reason: "Anthropic Messages has no logprobs"},
		{Field: "n", From: ClientProtocolChat, To: UpstreamAnthropic, Reason: "single completion only"},
		{Field: "presence_penalty / frequency_penalty", From: ClientProtocolChat, To: UpstreamAnthropic, Reason: "not on Messages"},
		{Field: "response_format json_schema", From: ClientProtocolChat, To: UpstreamAnthropic, Reason: "mapped loosely or dropped; no strict schema mirror"},
		{Field: "tool_choice parallel bool asymmetry", From: ClientProtocolChat, To: UpstreamAnthropic, Reason: "parallel tool disable folds into tool_choice disable_parallel_tool_use"},
	}
}

// AnthropicToChatRequestDrops documents Anthropic-only request fields lost when
// translating Messages into ChatRequest (and thus into OpenAI/Responses rebuilds).
func AnthropicToChatRequestDrops() []RequestFieldDrop {
	return []RequestFieldDrop{
		{Field: "cache_control", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "OpenAI chat has no Anthropic cache_control breakpoints"},
		{Field: "top_k", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "OpenAI chat rejects top_k"},
		{Field: "thinking.signature / redacted_thinking", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "OpenAI has no signed thinking envelope; rectifier strips for plain OpenAI"},
		{Field: "server_tool_use / mcp / web_search blocks", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "degrade to text markers in ChatRequest"},
		{Field: "document blocks (non-file)", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "text documents flatten; PDF may become file part"},
		{Field: "metadata / unknown top-level", From: ClientProtocolAnthropic, To: UpstreamOpenAI, Reason: "ChatRequest is a typed subset"},
	}
}

// ChatToResponsesRequestDrops documents fields dropped when rebuilding Responses
// input from ChatRequest.
func ChatToResponsesRequestDrops() []RequestFieldDrop {
	return []RequestFieldDrop{
		{Field: "top_k", From: ClientProtocolChat, To: UpstreamResponses, Reason: "Responses has no top_k"},
		{Field: "stop sequences asymmetry", From: ClientProtocolChat, To: UpstreamResponses, Reason: "not all OpenAI stop shapes map 1:1"},
		{Field: "logprobs / n", From: ClientProtocolChat, To: UpstreamResponses, Reason: "not modeled on ChatRequest rebuild path"},
	}
}

// AnthropicToOpenAIStreamDrops documents Anthropic SSE fields lost on the
// single-hop Anthropic → OpenAI chat conversion.
func AnthropicToOpenAIStreamDrops() []StreamFieldDrop {
	return []StreamFieldDrop{
		{Field: "signature_delta", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "OpenAI deltas have no thinking signature channel"},
		{Field: "content_block index semantics", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "OpenAI uses choice.delta; block indices are not preserved"},
		{Field: "message.id / stop_sequence", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "OpenAI chunk id is synthetic; stop_sequence unused"},
		{Field: "cache_creation_input_tokens detail", From: UpstreamAnthropic, To: ClientProtocolChat, Reason: "folded into prompt_tokens_details when possible; write-side may drop"},
	}
}

// OpenAIToAnthropicStreamDrops documents OpenAI chat SSE fields lost on the
// single-hop OpenAI → Anthropic conversion (gateway RelayAnthropicStream).
func OpenAIToAnthropicStreamDrops() []StreamFieldDrop {
	return []StreamFieldDrop{
		{Field: "logprobs", From: UpstreamOpenAI, To: ClientProtocolAnthropic, Reason: "Anthropic SSE has no token logprobs"},
		{Field: "choice.index > 0 / n>1", From: UpstreamOpenAI, To: ClientProtocolAnthropic, Reason: "Messages stream is single-message"},
		{Field: "role delta after start", From: UpstreamOpenAI, To: ClientProtocolAnthropic, Reason: "role is fixed on message_start"},
		{Field: "tool argument fragment streaming", From: UpstreamOpenAI, To: ClientProtocolAnthropic, Reason: "arguments buffered and emitted once as input_json_delta for parse safety"},
	}
}

// MapAnthropicStopToOpenAI converts an Anthropic stop_reason to an OpenAI
// finish_reason. Unknown values become "stop".
func MapAnthropicStopToOpenAI(reason string) string {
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
