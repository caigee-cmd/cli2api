import { useLayoutEffect, useRef, useState } from 'react'
import { formatLatency } from '@/lib/format'
import { prefersReducedMotion } from '@/lib/motionPreferences'
import type { RequestAttempt, RequestLog } from '@/api/logs'

/*
 * Request timeline for one logged call.
 *
 * The bar layout — a span as wide as it took, placed where it started, with the
 * axis rescaling when the run outgrows it — follows affectui "Trace Waterfall"
 * (components/trace-waterfall-clean.tsx), https://github.com/flohoeller/affectui
 *
 * MIT License
 * Copyright (c) 2026 Florian Höller (adfects)
 *
 * Permission is hereby granted, free of charge, to any person obtaining a copy
 * of this software and associated documentation files (the "Software"), to deal
 * in the Software without restriction, including without limitation the rights
 * to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
 * copies of the Software, and to permit persons to whom the Software is
 * furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in all
 * copies or substantial portions of the Software.
 *
 * THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
 * IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
 * FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
 * AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
 * LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
 * OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
 * SOFTWARE.
 *
 * Local changes: the spans are this console's request attempts (account, status,
 * latency) rather than an agent trace tree; colors come from the console status
 * tokens instead of the original indigo/teal kind palette; the axis and bars
 * ease with the console's 220ms motion instead of a 720ms rescale.
 */

const RESCALE_MS = 220

type Translate = (key: string, vars?: Record<string, string | number>) => string

type Span = {
  id: string
  index: number
  name: string
  detail: string
  start: number
  end: number
  tone: 'success' | 'warning' | 'danger' | 'muted'
  latency?: number | null
}

const TONES = {
  success: 'var(--success)',
  warning: 'var(--warning)',
  danger: 'var(--danger)',
  muted: 'var(--muted)',
} as const

function toneOf(status: string): Span['tone'] {
  if (status === 'ok') return 'success'
  if (status === 'streaming' || status === 'started' || status === 'incomplete' || status === 'failover') return 'warning'
  if (status === 'error' || status === 'canceled') return 'danger'
  return 'muted'
}

function spansOf(log: RequestLog, nameOf: (accountId?: string) => string): Span[] {
  const origin = Date.parse(log.created_at)
  const base = Number.isFinite(origin) ? origin : 0
  const attempts = [...(log.attempts ?? [])].sort((a, b) => a.attempt_index - b.attempt_index)
  return attempts.map((attempt) => spanOf(attempt, base, nameOf))
}

function spanOf(attempt: RequestAttempt, base: number, nameOf: (accountId?: string) => string): Span {
  const started = Date.parse(attempt.started_at)
  const start = Number.isFinite(started) ? Math.max(0, started - base) : 0
  const latency = attempt.latency_ms
  const finished = attempt.finished_at ? Date.parse(attempt.finished_at) : NaN
  const end = Number.isFinite(finished)
    ? Math.max(start, finished - base)
    : start + (latency != null && latency > 0 ? latency : 0)
  const detail = [attempt.route_model, attempt.error_kind, attempt.http_status ? String(attempt.http_status) : '']
    .filter(Boolean)
    .join(' · ')
  return {
    id: attempt.id,
    index: attempt.attempt_index,
    name: nameOf(attempt.account_id),
    detail,
    start,
    end: Math.max(start, end),
    tone: toneOf(attempt.status),
    latency,
  }
}

/** Smallest axis that fits the run, rounded up to a readable step. */
function rangeFor(end: number) {
  const target = Math.max(end, 1)
  const steps = [1, 2, 5]
  let magnitude = 1
  for (let i = 0; i < 8; i += 1) {
    for (const step of steps) {
      const range = step * magnitude
      if (range >= target) return range
    }
    magnitude *= 10
  }
  return target
}

function useAxis(range: number) {
  const [shown, setShown] = useState(range)
  const from = useRef(range)
  useLayoutEffect(() => {
    if (prefersReducedMotion() || from.current === range) {
      from.current = range
      setShown(range)
      return
    }
    const start = from.current
    const began = performance.now()
    let frame = 0
    const tick = (now: number) => {
      const t = Math.min(1, (now - began) / RESCALE_MS)
      const eased = 1 - (1 - t) ** 3
      setShown(start + (range - start) * eased)
      if (t < 1) frame = requestAnimationFrame(tick)
      else from.current = range
    }
    frame = requestAnimationFrame(tick)
    return () => cancelAnimationFrame(frame)
  }, [range])
  return shown
}

export function RequestTimeline({
  log,
  nameOf,
  t,
}: {
  log: RequestLog
  nameOf: (accountId?: string) => string
  t: Translate
}) {
  const spans = spansOf(log, nameOf)
  const end = spans.reduce((max, span) => Math.max(max, span.end), 0)
  const axis = useAxis(rangeFor(end * 1.08))
  const ticks = [0, 0.5, 1].map((share) => ({ share, label: formatLatency(axis * share) }))

  if (spans.length === 0) return null

  return (
    <div className="space-y-2">
      <div className="relative h-4">
        {ticks.map((tick) => (
          <span
            key={tick.share}
            className="mono absolute top-0 -translate-x-1/2 text-caption text-muted first:translate-x-0 last:-translate-x-full"
            style={{ left: `${tick.share * 100}%` }}
          >
            {tick.label}
          </span>
        ))}
      </div>
      <ol className="space-y-1.5">
        {spans.map((span, index) => {
          const width = Math.max(0, span.end - span.start)
          const left = axis > 0 ? (span.start / axis) * 100 : 0
          const size = axis > 0 ? Math.max((width / axis) * 100, 0.8) : 0
          return (
            <li key={span.id} className="grid grid-cols-[9rem_minmax(0,1fr)] items-center gap-3">
              <div className="min-w-0">
                <div className="truncate text-caption font-medium text-foreground">
                  <span className="mono mr-1.5 text-muted">#{span.index || index + 1}</span>
                  {span.name}
                </div>
                {span.detail ? <div className="mono truncate text-caption text-muted">{span.detail}</div> : null}
              </div>
              <div className="relative h-2 rounded-full bg-surface-secondary">
                <span
                  className="absolute inset-y-0 rounded-full"
                  style={{
                    left: `${left}%`,
                    width: `${Math.min(size, 100 - left)}%`,
                    background: TONES[span.tone],
                    transition: prefersReducedMotion() ? undefined : `left ${RESCALE_MS}ms, width ${RESCALE_MS}ms`,
                  }}
                  title={formatLatency(span.latency ?? width)}
                />
              </div>
            </li>
          )
        })}
      </ol>
      <p className="text-caption text-muted">{t('logsTimelineHint')}</p>
    </div>
  )
}
