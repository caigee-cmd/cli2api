import type { ModelProbeResponse } from '@/api/overview'

/** Backend HandleModelProbe rejects batches above 100 unique model ids. */
export const MODEL_PROBE_BATCH_SIZE = 100

/** Trim, drop blanks and dedupe model ids while keeping their first-seen order. */
export function normalizeProbeModelIds(ids: string[]): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of ids) {
    const id = String(raw || '').trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    out.push(id)
  }
  return out
}

export function chunkModelIds(ids: string[], size = MODEL_PROBE_BATCH_SIZE): string[][] {
  const unique = normalizeProbeModelIds(ids)
  const limit = Math.max(1, Math.floor(size))
  const chunks: string[][] = []
  for (let index = 0; index < unique.length; index += limit) {
    chunks.push(unique.slice(index, index + limit))
  }
  return chunks
}

export function mergeProbeResponses(parts: ModelProbeResponse[]): ModelProbeResponse {
  const results = parts.flatMap((part) => part.results || [])
  const summary = parts.reduce(
    (total, part) => ({
      total: total.total + (part.summary?.total ?? 0),
      passed: total.passed + (part.summary?.passed ?? 0),
      failed: total.failed + (part.summary?.failed ?? 0),
      skipped: total.skipped + (part.summary?.skipped ?? 0),
    }),
    { total: 0, passed: 0, failed: 0, skipped: 0 },
  )
  const elapsed = parts.reduce((total, part) => total + (Number.isFinite(part.elapsed_ms) ? part.elapsed_ms : 0), 0)
  return { results, summary, elapsed_ms: elapsed }
}
