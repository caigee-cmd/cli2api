// Package minimaxcode implements an in-process adapter for the MiniMax Code
// subscription product (agent.minimax.cn / agent.minimax.io). It is not the
// MiniMax Open Platform API-key gateway.
//
// Authentication uses MiniMax Code's own OAuth 2.0 device flow with PKCE S256
// (public client mcode-public). Refresh tokens are single-use, so refreshes are
// serialized per account and persisted immediately. Chat speaks the Anthropic
// Messages protocol the Code CLI uses and is translated to/from the gateway's
// OpenAI-compatible surface. Model discovery reads the live catalog with a
// static fallback; quota reads the desktop client's read-only membership and
// credit-detail endpoints so the console can show numeric credits and package
// expiry. Reasoning is wired for both model modes: switchable thinking for
// MiniMax-M3 and output_config.effort for MiniMax-M3.1-Flash.
package minimaxcode
