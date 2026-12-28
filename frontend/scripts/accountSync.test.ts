import assert from 'node:assert/strict'
import {
  createAccountSync,
  mergeAccountSnapshot,
  mergeSingleAccount,
} from '../src/lib/accountSync.ts'
import type { AccountRow } from '../src/lib/account.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

function row(id: string, extra: Partial<AccountRow> = {}): AccountRow {
  return { id, name: id, provider: 'qoder', enabled: true, status: 'ready', ...extra } as AccountRow
}

// ---------------------------------------------------------------------------
// Event ordering
// ---------------------------------------------------------------------------
run('first event for an unknown account is accepted', () => {
  const sync = createAccountSync()
  assert.equal(sync.noteEvent(1), true)
  assert.equal(sync.acceptEvent('a', 1), true)
  assert.equal(sync.appliedKey('a'), 1)
})

run('an event at or below an applied event key is dropped', () => {
  const sync = createAccountSync()
  sync.noteEvent(5)
  assert.equal(sync.acceptEvent('a', 5), true)
  assert.equal(sync.acceptEvent('a', 5), false, 'duplicate replay must not reapply')
  assert.equal(sync.acceptEvent('a', 4), false, 'older event must not overwrite')
  assert.equal(sync.appliedKey('a'), 5)
})

run('an event older than an applied snapshot is dropped', () => {
  const sync = createAccountSync()
  sync.noteEvent(9)
  const issued = sync.issueSeq()
  assert.equal(issued, 9)
  assert.equal(sync.acceptSnapshot('a', issued), true)
  assert.equal(sync.acceptEvent('a', 9), false)
  assert.equal(sync.acceptEvent('a', 8), false)
  assert.equal(sync.acceptEvent('a', 10), true, 'newer event still applies')
})

run('a snapshot issued before an already-applied event is rejected', () => {
  const sync = createAccountSync()
  sync.noteEvent(3)
  const issued = sync.issueSeq()
  // The event for this account arrives while the request is still in flight.
  sync.noteEvent(7)
  assert.equal(sync.acceptEvent('a', 7), true)
  assert.equal(sync.acceptSnapshot('a', issued), false, 'stale snapshot must not overwrite')
  assert.equal(sync.appliedKey('a'), 7)
})

run('a snapshot issued after the newest applied event is accepted', () => {
  const sync = createAccountSync()
  sync.noteEvent(4)
  assert.equal(sync.acceptEvent('a', 4), true)
  sync.noteEvent(6)
  assert.equal(sync.acceptEvent('a', 6), true)
  const issued = sync.issueSeq()
  assert.equal(issued, 6)
  assert.equal(sync.acceptSnapshot('a', issued), true)
  assert.equal(sync.appliedKey('a'), 6)
})

run('two overlapping reads resolve by issue order, not arrival order', () => {
  const sync = createAccountSync()
  const first = sync.issueSeq()
  sync.noteEvent(1)
  const second = sync.issueSeq()
  // The later-issued read lands first, then the earlier one arrives late.
  assert.equal(sync.acceptSnapshot('a', second), true)
  assert.equal(sync.acceptSnapshot('a', first), false)
})

run('a repeat read with the same stamp is accepted', () => {
  const sync = createAccountSync()
  const issued = sync.issueSeq()
  assert.equal(sync.acceptSnapshot('a', issued), true)
  assert.equal(sync.acceptSnapshot('a', issued), true)
})

run('unusable seq values are ignored', () => {
  const sync = createAccountSync()
  assert.equal(sync.noteEvent(Number.NaN), false)
  assert.equal(sync.noteEvent(0), false)
  assert.equal(sync.noteEvent(-3), false)
  assert.equal(sync.noteEvent(2.5), false)
  assert.equal(sync.highWaterSeq(), 0)
  assert.equal(sync.acceptEvent('a', Number.NaN), false)
  assert.equal(sync.acceptEvent('', 1), false)
  assert.equal(sync.appliedKey('a'), undefined)
})

run('a server restart lowers the baseline and clears keys', () => {
  const sync = createAccountSync()
  sync.noteEvent(40)
  assert.equal(sync.acceptEvent('a', 40), true)
  // New process: seq restarts from 1.
  assert.equal(sync.noteEvent(1), true)
  assert.equal(sync.highWaterSeq(), 1)
  assert.equal(sync.appliedKey('a'), undefined)
  assert.equal(sync.acceptEvent('a', 1), true)
})

run('reset clears state', () => {
  const sync = createAccountSync()
  sync.noteEvent(3)
  sync.acceptEvent('a', 3)
  sync.reset()
  assert.equal(sync.highWaterSeq(), 0)
  assert.equal(sync.appliedKey('a'), undefined)
})

// ---------------------------------------------------------------------------
// List merge
// ---------------------------------------------------------------------------
run('merge applies fresh rows and drops deleted accounts', () => {
  const sync = createAccountSync()
  const current = [row('a'), row('b')]
  const merged = mergeAccountSnapshot(current, [row('a', { name: 'A2' }), row('c')], sync, 0)
  assert.deepEqual(merged.rows.map((r) => r.id), ['a', 'c'])
  assert.deepEqual(merged.applied, ['a', 'c'])
  assert.deepEqual(merged.rejected, [])
  assert.equal(merged.rows[0].name, 'A2')
})

run('merge keeps the current row object when the snapshot is older than an event', () => {
  const sync = createAccountSync()
  const current = [row('a', { name: 'from-event' })]
  const issued = sync.issueSeq()
  sync.noteEvent(2)
  assert.equal(sync.acceptEvent('a', 2), true)
  const merged = mergeAccountSnapshot(current, [row('a', { name: 'from-api' })], sync, issued)
  assert.deepEqual(merged.rejected, ['a'])
  assert.equal(merged.rows[0], current[0], 'row identity must be preserved for memoized cards')
  assert.equal(merged.rows[0].name, 'from-event')
})

run('merge still shows an unknown account whose snapshot lost to a newer event', () => {
  const sync = createAccountSync()
  const issued = sync.issueSeq()
  sync.noteEvent(4)
  assert.equal(sync.acceptEvent('new', 4), true)
  const merged = mergeAccountSnapshot([], [row('new')], sync, issued)
  assert.deepEqual(merged.rows.map((r) => r.id), ['new'])
  assert.deepEqual(merged.adopted, ['new'])
  // The newer event key stays in place, so an even older read is still refused.
  assert.equal(sync.appliedKey('new'), 4)
  assert.equal(sync.acceptSnapshot('new', issued), false)
})

run('merge preserves incoming order', () => {
  const sync = createAccountSync()
  const merged = mergeAccountSnapshot([row('a'), row('b')], [row('b'), row('a')], sync, 0)
  assert.deepEqual(merged.rows.map((r) => r.id), ['b', 'a'])
})

run('a mixed merge reports applied and rejected accounts separately', () => {
  const sync = createAccountSync()
  const current = [row('a', { name: 'a-current' }), row('b', { name: 'b-current' })]
  const issued = sync.issueSeq()
  sync.noteEvent(3)
  assert.equal(sync.acceptEvent('b', 3), true)
  const merged = mergeAccountSnapshot(
    current,
    [row('a', { name: 'a-new' }), row('b', { name: 'b-new' })],
    sync,
    issued,
  )
  assert.deepEqual(merged.applied, ['a'])
  assert.deepEqual(merged.rejected, ['b'])
  assert.equal(merged.rows[0].name, 'a-new')
  assert.equal(merged.rows[1].name, 'b-current')
})

// ---------------------------------------------------------------------------
// Single-account merge
// ---------------------------------------------------------------------------
run('single merge replaces a matching row', () => {
  const sync = createAccountSync()
  const current = [row('a'), row('b')]
  const result = mergeSingleAccount(current, row('a', { name: 'refreshed' }), sync, 0)
  assert.equal(result.accepted, true)
  assert.equal(result.rows[0].name, 'refreshed')
  assert.equal(result.rows[1], current[1], 'untouched rows keep identity')
})

run('single merge appends an account the list did not have', () => {
  const sync = createAccountSync()
  const result = mergeSingleAccount([row('a')], row('z'), sync, 0)
  assert.equal(result.accepted, true)
  assert.deepEqual(result.rows.map((r) => r.id), ['a', 'z'])
})

run('single merge refuses a stale refresh and returns the same array', () => {
  const sync = createAccountSync()
  const current = [row('a', { name: 'event' })]
  const issued = sync.issueSeq()
  sync.noteEvent(5)
  assert.equal(sync.acceptEvent('a', 5), true)
  const result = mergeSingleAccount(current, row('a', { name: 'api' }), sync, issued)
  assert.equal(result.accepted, false)
  assert.equal(result.rows, current)
})

run('ordering does not depend on wall-clock time', () => {
  // Same interleaving, two very different clocks: the outcome is identical
  // because no decision reads Date.now().
  const decide = () => {
    const sync = createAccountSync()
    const issued = sync.issueSeq()
    sync.noteEvent(1)
    sync.acceptEvent('a', 1)
    const snapshot = sync.acceptSnapshot('a', issued)
    const later = sync.acceptEvent('a', 2)
    return { snapshot, later }
  }
  assert.deepEqual(decide(), { snapshot: false, later: true })
  assert.deepEqual(decide(), { snapshot: false, later: true })
})

console.log('all accountSync tests passed')
