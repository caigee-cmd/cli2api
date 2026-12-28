import assert from 'node:assert/strict'
import { chunkModelIds, mergeProbeResponses, normalizeProbeModelIds } from '../src/lib/modelProbe.ts'
import type { ModelProbeResponse } from '../src/api/overview.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

run('normalizeProbeModelIds trims, drops blanks and dedupes', () => {
  assert.deepEqual(normalizeProbeModelIds([' a ', '', 'b', 'a', '  ', 'c']), ['a', 'b', 'c'])
})

run('chunkModelIds splits at the backend batch ceiling', () => {
  const ids = Array.from({ length: 250 }, (_, index) => `m-${index}`)
  const chunks = chunkModelIds(ids)
  assert.equal(chunks.length, 3)
  assert.equal(chunks[0].length, 100)
  assert.equal(chunks[1].length, 100)
  assert.equal(chunks[2].length, 50)
  assert.equal(new Set(chunks.flat()).size, 250)
})

run('chunkModelIds dedupes before chunking', () => {
  const chunks = chunkModelIds(['m-1', 'm-1', 'm-2', 'm-2'], 1)
  assert.deepEqual(chunks, [['m-1'], ['m-2']])
  assert.deepEqual(chunkModelIds([]), [])
})

run('mergeProbeResponses keeps every result and sums summary + elapsed', () => {
  const part = (models: string[], passed: number, failed: number, elapsed: number): ModelProbeResponse => ({
    results: models.map((model, index) => ({
      model,
      ok: index < passed,
      latency_ms: 10 + index,
    })),
    summary: { total: models.length, passed, failed, skipped: 0 },
    elapsed_ms: elapsed,
  })
  const merged = mergeProbeResponses([
    part(['a', 'b'], 2, 0, 120),
    part(['c', 'd', 'e'], 1, 2, 80),
  ])
  assert.deepEqual(merged.results.map((item) => item.model), ['a', 'b', 'c', 'd', 'e'])
  assert.deepEqual(merged.summary, { total: 5, passed: 3, failed: 2, skipped: 0 })
  assert.equal(merged.elapsed_ms, 200)
})

run('mergeProbeResponses handles an empty batch list', () => {
  assert.deepEqual(mergeProbeResponses([]), {
    results: [],
    summary: { total: 0, passed: 0, failed: 0, skipped: 0 },
    elapsed_ms: 0,
  })
})

console.log('all modelProbe tests passed')
