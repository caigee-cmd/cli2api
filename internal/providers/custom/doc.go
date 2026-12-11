// Package custom implements the generic custom-endpoint provider.
//
// One account is one endpoint: a base URL plus the key that endpoint expects.
// There is no child process, no browser login, and no reverse proxy; chat goes
// straight from this process to the address the operator pasted. The family
// covers OpenAI-compatible relays, hosted gateways, Ollama/vLLM servers, and
// vendor APIs that already speak one of the three wire protocols.
//
// The wire is pinned per endpoint (openai, anthropic, responses) or left on
// auto, where a model prefix (anthropic/, responses/, openai/) selects it for
// one call. ChatStream always returns OpenAI chat-completions deltas: Anthropic
// and Responses upstreams are translated on the fly, so every client sees one
// dialect. /v1/responses clients use the shared chat-form translation instead
// of native passthrough.
//
// The catalog comes from GET {base}/models, or from the operator's manual list
// when one is saved. A manual list is authoritative: it skips the upstream
// call, so endpoints without a model route still work. Reasoning levels are
// not invented for this family; the account catalog declares none.
//
// Balance is not guessed. The operator turns on a CC Switch-style usage query:
// a built-in template (generic, New API, New API token, Sub2API, OpenAI billing,
// SiliconFlow, OpenRouter) or a custom script with a request and an extractor.
// The result is stored as credits. Until a query is enabled, the balance stays
// unknown.
package custom
