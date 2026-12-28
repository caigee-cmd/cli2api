/**
 * Deterministic merge order for the accounts page.
 *
 * The page has three writers for one account row: the list reload, the
 * single-account refresh, and the SSE event stream. Responses can arrive in
 * any order, so the page needs one ordering rule that does not depend on the
 * browser clock (a skewed client, a paused tab, or a slow response would make
 * a wall-clock comparison drop or resurrect the wrong state).
 *
 * The rule is built on the server's own event sequence (`seq` on every
 * `/api/events` frame, monotonic per bus):
 *
 * - Every event carries its own `seq`.
 * - Every API read is stamped with the highest `seq` the page had already seen
 *   when the request was *issued*. The server cannot answer with state older
 *   than the events the page already received, so a response stamped `S`
 *   supersedes every event with `seq <= S`.
 * - A per-account key records the newest applied position. An update is
 *   applied only when it is at least as new as that key, which makes the
 *   outcome identical no matter how the responses interleave.
 *
 * A snapshot that is older than an already-applied event for the same account
 * is rejected: that is the "old snapshot must not overwrite new state" case.
 * Events at or below an applied snapshot key are dropped for the same reason.
 */
import type { AccountRow } from './account.ts'

type AppliedEntry = {
  key: number
  source: 'api' | 'event'
}

export type AccountSync = {
  /** Highest server event seq observed so far. */
  highWaterSeq(): number
  /** Stamp to attach to an API read; call before the request is sent. */
  issueSeq(): number
  /**
   * Records one received event seq. Returns false for an unusable seq.
   * A seq below the high-water mark means the server bus restarted: the
   * baseline moves down and per-account keys are cleared so the new stream is
   * not treated as permanently stale.
   */
  noteEvent(seq: number): boolean
  /** True when this event is newer than everything already applied. */
  acceptEvent(id: string, seq: number): boolean
  /** True when a snapshot issued at `issuedSeq` may replace the current row. */
  acceptSnapshot(id: string, issuedSeq: number): boolean
  /** Newest applied position for an account, or undefined when untouched. */
  appliedKey(id: string): number | undefined
  reset(): void
}

function usableSeq(seq: number): boolean {
  return Number.isFinite(seq) && Number.isSafeInteger(seq) && seq > 0
}

export function createAccountSync(): AccountSync {
  let high = 0
  const applied = new Map<string, AppliedEntry>()

  return {
    highWaterSeq: () => high,
    issueSeq: () => high,
    noteEvent(seq: number) {
      if (!usableSeq(seq)) return false
      if (seq < high) applied.clear()
      high = seq
      return true
    },
    acceptEvent(id: string, seq: number) {
      if (!id || !usableSeq(seq)) return false
      const entry = applied.get(id)
      // Strictly newer only: an event at or below an applied snapshot key is
      // already reflected in that snapshot.
      if (entry && seq <= entry.key) return false
      applied.set(id, { key: seq, source: 'event' })
      return true
    },
    acceptSnapshot(id: string, issuedSeq: number) {
      if (!id || !Number.isFinite(issuedSeq) || issuedSeq < 0) return false
      const entry = applied.get(id)
      // At or after the newest applied position: a snapshot issued at S
      // supersedes every event with seq <= S, and a later read with the same
      // stamp is at least as fresh.
      if (entry && issuedSeq < entry.key) return false
      applied.set(id, { key: issuedSeq, source: 'api' })
      return true
    },
    appliedKey(id: string) {
      return applied.get(id)?.key
    },
    reset() {
      high = 0
      applied.clear()
    },
  }
}

export type SnapshotMerge = {
  rows: AccountRow[]
  /** Accounts whose incoming row was applied. */
  applied: string[]
  /** Accounts kept on their previous row because the snapshot was older. */
  rejected: string[]
  /** Accounts the page did not know yet; kept so a newer event cannot hide them. */
  adopted: string[]
}

/**
 * Merges one list response into the current rows.
 *
 * Incoming order wins (the server owns list membership, so an account that
 * disappeared from the response was deleted). A row whose snapshot is older
 * than an already-applied event keeps its current object, which also keeps the
 * memoized card from re-rendering with reverted state.
 */
export function mergeAccountSnapshot(
  current: AccountRow[],
  incoming: AccountRow[],
  sync: AccountSync,
  issuedSeq: number,
): SnapshotMerge {
  const byId = new Map<string, AccountRow>()
  for (const row of current) byId.set(row.id, row)
  const rows: AccountRow[] = []
  const applied: string[] = []
  const rejected: string[] = []
  const adopted: string[] = []
  for (const row of incoming) {
    const existing = byId.get(row.id)
    const accepted = sync.acceptSnapshot(row.id, issuedSeq)
    if (accepted) {
      rows.push(row)
      applied.push(row.id)
      continue
    }
    if (existing) {
      rows.push(existing)
      rejected.push(row.id)
      continue
    }
    // Unknown account with a newer event already applied: list membership is
    // still authoritative, so show the row and leave the newer key in place.
    rows.push(row)
    adopted.push(row.id)
  }
  return { rows, applied, rejected, adopted }
}

/** Applies one single-account snapshot, keeping the current row when stale. */
export function mergeSingleAccount(
  current: AccountRow[],
  incoming: AccountRow,
  sync: AccountSync,
  issuedSeq: number,
): { rows: AccountRow[]; accepted: boolean } {
  const accepted = sync.acceptSnapshot(incoming.id, issuedSeq)
  if (!accepted) return { rows: current, accepted: false }
  const exists = current.some((row) => row.id === incoming.id)
  return {
    rows: exists
      ? current.map((row) => (row.id === incoming.id ? incoming : row))
      : [...current, incoming],
    accepted: true,
  }
}
