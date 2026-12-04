// Package quality owns the gateway's quality model: the metric definitions,
// completeness verdict, bounded outcome sample, and the pure SLO gate
// evaluation.
//
// This package is a leaf utility: it imports only the standard library. It
// deliberately contains no HTTP, store, executor, or provider dependency so
// the same definitions can be exercised by gateway relay instrumentation,
// stats aggregation, and tests without crossing package boundaries.
//
// Metric vocabulary follows the mature LLM-serving terminology (IETF LLM
// benchmarking drafts, NVIDIA AIPerf, Bifrost gateway observability):
//
//   - TTFT (time to first token): acceptance → first non-empty content token.
//   - Head wait: acceptance → upstream response head (headers + first byte).
//   - E2E latency: acceptance → terminal frame flushed.
//   - Full-request output rate: completion tokens / E2E latency.
//   - Decode-only output rate: tokens after the first / generation window.
//   - TPOT: generation window / (output tokens − 1), seconds per output token.
package quality
