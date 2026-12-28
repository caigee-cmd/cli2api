/**
 * Ordering and in-flight bookkeeping for the logs page loaders.
 *
 * The page has two kinds of loads: a manual/visible one (refresh button, filter
 * change, tab change) and a quiet 3-second poll of the runtime tab. Three
 * failure modes come from mixing them:
 *
 * 1. A quiet poll that started before a manual refresh can finish after it and
 *    repaint older rows. Each load takes a ticket; only the newest ticket may
 *    write state.
 * 2. Clearing the "manual in flight" flag or the loading state only when the
 *    ticket is still the newest leaves both stuck forever when another load
 *    started in the meantime, so the page stays in a permanent loading state and
 *    polling silently dies. The flag is therefore a counter that every manual
 *    load releases unconditionally, and loading resolves when the counter
 *    reaches zero.
 * 3. A poll must not start while a manual load is in flight; `canPoll` exposes
 *    that in one place instead of a flag that the poll tick and the loader
 *    both mutate.
 */
export type LoadTicket = {
  /** Monotonic ticket number for this load. */
  readonly seq: number
  /** True while no newer load has started on the same coordinator. */
  isLatest(): boolean
  /** Releases the manual-load slot. Safe to call more than once. */
  release(): void
}

export type LoadCoordinator = {
  begin(quiet: boolean): LoadTicket
  /** False while any manual (non-quiet) load is in flight. */
  canPoll(): boolean
  /** Number of manual loads currently in flight. */
  manualInFlight(): number
  /** Newest ticket number issued so far. */
  latestSeq(): number
}

export function createLoadCoordinator(): LoadCoordinator {
  let seq = 0
  let manual = 0
  return {
    begin(quiet: boolean): LoadTicket {
      const ticket = ++seq
      const holdsManualSlot = !quiet
      if (holdsManualSlot) manual += 1
      let released = false
      return {
        seq: ticket,
        isLatest: () => ticket === seq,
        release() {
          if (released) return
          released = true
          if (holdsManualSlot) manual = Math.max(0, manual - 1)
        },
      }
    },
    canPoll: () => manual === 0,
    manualInFlight: () => manual,
    latestSeq: () => seq,
  }
}
