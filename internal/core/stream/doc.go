// Package stream owns protocol-agnostic SSE framing helpers and OpenAI chat
// delta/usage parsers used by the public gateway relays.
//
// Gateway HTTP handlers stay in internal/gateway; they call Relay* there for
// tool-name restore, hop selection, and executor error classification. Pure
// frame/stats types live here so gateway stays an HTTP shell over protocol IO.
package stream
