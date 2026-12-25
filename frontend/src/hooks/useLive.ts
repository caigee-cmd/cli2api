import { useEffect, useSyncExternalStore } from 'react'
import { fetchLive, liveFrameKey, type LiveSnapshot } from '@/api/live'

export const LIVE_POLL_MS = 3000
/** Samples kept client-side for the ~60s concurrency sparkline. */
export const LIVE_SAMPLES = Math.round(60_000 / LIVE_POLL_MS)

export type LiveSample = { at: number; value: number }

/** Faster poll while InflightLiveCard is expanded. 1s still gives two
 *  samples across the ~1.6s select-dwell window without hammering /api/live. */
export const LIVE_POLL_EXPANDED_MS = 1000

let liveFrame: LiveSnapshot | null = null
let liveFrameToken = ''
let liveSamples: LiveSample[] = []
const frameListeners = new Set<() => void>()
const sampleListeners = new Set<() => void>()

function subscribeFrame(listener: () => void) {
  frameListeners.add(listener)
  return () => { frameListeners.delete(listener) }
}

function subscribeSamples(listener: () => void) {
  sampleListeners.add(listener)
  return () => { sampleListeners.delete(listener) }
}

function getFrame() {
  return liveFrame
}

function getSamples() {
  return liveSamples
}

function publishFrame(data: LiveSnapshot) {
  const token = liveFrameKey(data)
  if (token === liveFrameToken && liveFrame) return
  liveFrame = data
  liveFrameToken = token
  frameListeners.forEach((listener) => listener())
}

function publishSample(value: number, keep: number) {
  liveSamples = [...liveSamples, { at: Date.now(), value }].slice(-keep)
  sampleListeners.forEach((listener) => listener())
}

/** Account chips and the pool in-flight cell. Does not follow the sparkline. */
export function useLiveFrame() {
  return useSyncExternalStore(subscribeFrame, getFrame, getFrame)
}

/**
 * Polls /api/live while the document is visible. Keeps the last good snapshot
 * on error so the strip never flashes back to a placeholder.
 * Pass a shorter `intervalMs` while the inflight card is open so selecting /
 * queue→slot handoffs are not missed between the default 2.5s ticks.
 * The frame and the sparkline notify separately, so a new sample does not
 * rebuild the queue or the rest of the overview.
 */
export function useLive(opts?: { intervalMs?: number }) {
  const intervalMs = opts?.intervalMs ?? LIVE_POLL_MS
  const live = useSyncExternalStore(subscribeFrame, getFrame, getFrame)
  const samples = useSyncExternalStore(subscribeSamples, getSamples, getSamples)

  useEffect(() => {
    let cancelled = false
    let inflight = false
    let timer: ReturnType<typeof setInterval> | null = null
    const keep = Math.max(LIVE_SAMPLES, Math.round(60_000 / intervalMs))
    const tick = () => {
      if (document.hidden || inflight) return
      inflight = true
      void fetchLive()
        .then((data) => {
          if (cancelled) return
          publishFrame(data)
          publishSample(data.in_flight, keep)
        })
        .catch(() => { /* keep last good snapshot */ })
        .finally(() => { inflight = false })
    }
    const start = () => {
      if (timer || document.hidden) return
      tick()
      timer = setInterval(tick, intervalMs)
    }
    const stop = () => {
      if (timer) clearInterval(timer)
      timer = null
    }
    const onVisibility = () => (document.hidden ? stop() : start())
    start()
    document.addEventListener('visibilitychange', onVisibility)
    return () => {
      cancelled = true
      stop()
      document.removeEventListener('visibilitychange', onVisibility)
    }
  }, [intervalMs])

  return { live, samples }
}
