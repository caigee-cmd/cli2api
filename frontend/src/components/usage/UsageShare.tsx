import { Button } from '@heroui/react'
import { useLayoutEffect, useRef, useState } from 'react'
import { CountUp } from '@/components/overview/CountUp'
import { formatPercent } from '@/lib/format'
import { duration, prefersReducedMotion } from '@/lib/motion'

const MAX_PARTS = 8
const OTHER_ID = '__other__'

function colorFor(id: string) {
  if (id === OTHER_ID) return 'var(--muted)'
  let hash = 0
  for (const char of id) hash = (hash * 31 + char.charCodeAt(0)) >>> 0
  return `var(--chart-${(hash % 8) + 1})`
}

export type UsageSharePart = {
  id: string
  label: string
  value: number
}

/**
 * Request share for the current usage dimension.
 * Segment widths ease, rows that stay in the list glide to their new rank,
 * and pointing at a slice rolls the figure to that slice.
 */
export function UsageShare({
  parts,
  totalLabel,
  otherLabel,
  format,
  onOpen,
  onActiveChange,
}: {
  parts: UsageSharePart[]
  totalLabel: string
  otherLabel: string
  format: (value: number) => string
  onOpen?: (id: string) => void
  onActiveChange?: (id: string | null) => void
}) {
  const [active, setActive] = useState<string | null>(null)
  const rowRefs = useRef(new Map<string, HTMLLIElement>())
  const tops = useRef(new Map<string, number>())

  const ranked = [...parts]
    .filter((part) => part.value > 0 && part.id)
    .sort((a, b) => b.value - a.value || a.label.localeCompare(b.label))
  const shown = ranked.length <= MAX_PARTS
    ? ranked
    : [
        ...ranked.slice(0, MAX_PARTS - 1),
        {
          id: OTHER_ID,
          label: otherLabel,
          value: ranked.slice(MAX_PARTS - 1).reduce((sum, part) => sum + part.value, 0),
        },
      ]
  const total = shown.reduce((sum, part) => sum + part.value, 0)
  const order = shown.map((part) => part.id).join('|')
  const activePart = shown.find((part) => part.id === active) ?? null
  const figure = activePart?.value ?? total

  const focus = (id: string | null) => {
    setActive(id)
    onActiveChange?.(id)
  }

  useLayoutEffect(() => {
    const next = new Map<string, number>()
    rowRefs.current.forEach((el, key) => next.set(key, el.offsetTop))
    if (!prefersReducedMotion()) {
      next.forEach((y, key) => {
        const before = tops.current.get(key)
        const el = rowRefs.current.get(key)
        if (el && before !== undefined && before !== y) {
          el.animate(
            [{ transform: `translateY(${before - y}px)` }, { transform: 'none' }],
            { duration: duration.calm * 1000, easing: 'cubic-bezier(0.22, 1, 0.36, 1)' },
          )
        }
      })
    }
    tops.current = next
  }, [order])

  if (total <= 0) return null

  return (
    <div
      className="usage-share"
      data-hover={active ? '' : undefined}
      onMouseLeave={() => focus(null)}
      onBlur={(event) => {
        const next = event.relatedTarget
        if (!(next instanceof Node) || !event.currentTarget.contains(next)) focus(null)
      }}
    >
      <div className="flex items-baseline justify-between gap-3">
        <div className="min-w-0 truncate text-caption text-muted">{activePart?.label ?? totalLabel}</div>
        <CountUp value={figure} kind="compact" className="text-section font-semibold" />
      </div>
      <div className="usage-share__bar">
        {shown.map((part) => (
          <Button
            key={part.id}
            size="sm" variant="ghost"
            className="usage-share__seg"
            style={{ flexGrow: part.value, background: colorFor(part.id) }}
            data-active={active === part.id ? '' : undefined}
            aria-label={`${part.label} ${format(part.value)}`}
            onHoverStart={() => focus(part.id)}
            onFocus={() => focus(part.id)}
            onPress={part.id === OTHER_ID || !onOpen ? undefined : () => onOpen(part.id)}
          />
        ))}
      </div>
      <ol className="usage-share__rows">
        {shown.map((part) => {
          const open = part.id !== OTHER_ID && onOpen ? () => onOpen(part.id) : undefined
          return (
            <li
              key={part.id}
              ref={(el) => {
                if (el) rowRefs.current.set(part.id, el)
                else rowRefs.current.delete(part.id)
              }}
              className="usage-share__row"
              data-active={active === part.id ? '' : undefined}
            >
              <Button
                size="sm" variant="ghost"
                className="usage-share__hit"
                onHoverStart={() => focus(part.id)}
                onFocus={() => focus(part.id)}
                onPress={open}
              >
                <span className="usage-share__swatch" style={{ background: colorFor(part.id) }} />
                <span className="min-w-0 flex-1 truncate text-body">{part.label}</span>
                <span className="mono text-caption text-muted">{formatPercent(part.value / total)}</span>
                <span className="mono inline-flex w-16 justify-end text-body">
                  <CountUp value={part.value} kind="compact" />
                </span>
              </Button>
            </li>
          )
        })}
      </ol>
    </div>
  )
}
