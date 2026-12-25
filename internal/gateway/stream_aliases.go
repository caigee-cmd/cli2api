package gateway

import (
	"github.com/caigee-cmd/cli2api/internal/core/stream"
)

// Public stream types are owned by core/stream; gateway re-exports aliases so
// api facade tests and handlers keep stable names.
type (
	StreamRelayStats      = stream.RelayStats
	StreamFlushWriter     = stream.FlushWriter
	StreamRelayWriteError = stream.WriteError
)

const maxSSELineSize = stream.MaxLineSize

type countingReader = stream.CountingReader

func parseSSEFrame(lines []string) (eventName, data string) {
	return stream.ParseFrame(lines)
}

// IsStreamClientDisconnect reports a client-gone write failure during relay.
func IsStreamClientDisconnect(err error) bool {
	return stream.IsClientDisconnect(err)
}

// SSEDeltaFinishReason parses finish_reason from an OpenAI chat SSE data line.
func SSEDeltaFinishReason(line string) string {
	return stream.DeltaFinishReason(line)
}

// SSEDeltaHasToken reports whether an OpenAI chat SSE data line carries tokens.
func SSEDeltaHasToken(line string) bool {
	return stream.DeltaHasToken(line)
}

// ParseStreamUsageLine extracts token usage from an OpenAI chat SSE data line.
func ParseStreamUsageLine(line string) (StreamRelayStats, bool) {
	return stream.ParseUsageLine(line)
}

func parseStreamUsageLineWithSource(line, defaultSource string) (StreamRelayStats, bool) {
	return stream.ParseUsageLineWithSource(line, defaultSource)
}

// parseStreamUsagePayloadWithSource decodes an already-unwrapped SSE data
// payload, so relays that hold the bytes avoid rebuilding a "data: " line.
func parseStreamUsagePayloadWithSource(payload []byte, defaultSource string) (StreamRelayStats, bool) {
	return stream.ParseUsagePayloadWithSource(payload, defaultSource)
}

func newStreamWriteError(err error) *StreamRelayWriteError {
	return stream.NewWriteError(err)
}
