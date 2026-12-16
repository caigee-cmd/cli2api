// Package deveco implements the Huawei DevEco Code in-process provider.
//
// The wire facts (host cn.devecostudio.huawei.com, the /sse/codeGenie/maas/v2
// chat gateway and its /no-stream twin, the modelConfig catalog,
// exitSessionQueue slot release, the header set and the body quirks) were
// cross-checked against the community opencode-deveco project
// (https://github.com/wenyinos/opencode-deveco), a TypeScript local HTTP proxy
// for opencode. No code is copied; this package is an independent Go
// implementation on cli2api's Provider Adapter surface.
//
// The adapter is CN-only and in-process: Huawei browser OAuth login, a
// modelConfig-backed catalog, SSE chat with the DevEco body normalizations,
// a per-account concurrency gate (1 slot, queue 3, 1s cooldown), and the
// exitSessionQueue slot release wrapped on the response body.
package deveco
