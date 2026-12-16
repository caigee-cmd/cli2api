package translate

import (
	"io"
)

// HeaderStreamFormat is set on provider ChatStream responses when the body is
// not OpenAI chat-completions SSE. Gateway reads it (via executor.StreamResult)
// so cross-protocol relays stay single-hop.
const HeaderStreamFormat = "X-CLI2API-Stream-Format"

// StreamFormat values for HeaderStreamFormat / providers.StreamFormat*.
const (
	StreamFormatOpenAIChat = ""
	StreamFormatAnthropic  = "anthropic"
	StreamFormatResponses  = "responses"
)

// AnthropicSSEToOpenAIChat is the single-hop converter for Anthropic upstream
// SSE → OpenAI chat-completions deltas. Prefer this over collecting into a
// ChatOutcome and rebuilding when the client entry is chat completions.
func AnthropicSSEToOpenAIChat(dst io.Writer, src io.Reader, model string) error {
	return RelayUpstreamStream(dst, src, UpstreamAnthropic, model)
}

// ResponsesSSEToOpenAIChat is the single-hop converter for Responses upstream
// SSE → OpenAI chat-completions deltas.
func ResponsesSSEToOpenAIChat(dst io.Writer, src io.Reader, model string) error {
	return RelayUpstreamStream(dst, src, UpstreamResponses, model)
}

// ParseStreamFormat normalizes a stream-format header or adapter declaration.
func ParseStreamFormat(raw string) UpstreamProtocol {
	switch raw {
	case StreamFormatAnthropic: // same spelling as UpstreamAnthropic
		return UpstreamAnthropic
	case StreamFormatResponses: // same spelling as UpstreamResponses
		return UpstreamResponses
	case string(UpstreamOpenAI), StreamFormatOpenAIChat:
		return UpstreamOpenAI
	default:
		return UpstreamOpenAI
	}
}
