// Package opencode implements the OpenCode in-process provider.
//
// OpenCode is one family with two official gateways, selected by region:
// go is the subscription gateway and zen is the pay-as-you-go gateway.
// Auth is a pasted API key. There is no browser login, no device grant,
// and no child process.
//
// A model id picks the upstream wire. GPT, Grok, and Muse Spark use OpenAI
// Responses. MiniMax and Qwen use Anthropic Messages, except Zen's
// qwen3.8-max, which stays on Chat Completions. Every other catalog id uses
// Chat Completions. Gemini and System One models are refused: they are not
// on these gateways. The routing table is fixed; this package does not
// accept a per-account protocol override.
//
// The adapter normalizes Responses and Anthropic streams back to OpenAI
// chat-completion deltas, which is the dialect ChatStream is required to
// return. Protocol facts follow the public OpenCode Go and Zen gateways.
package opencode
