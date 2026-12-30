import { useMemo, useState, type ReactNode } from 'react'
import { Card, EmptyState, ListBox, Skeleton } from '@heroui/react'
import { ProviderMark } from '@/components/ProviderMark'
import { SearchBar } from '@/components/ui/SearchBar'
import { useI18n } from '@/hooks/useI18n'

export type ProviderTileOption = {
  id: string
  provider: string
  label: string
  /** Short line under the title (region / endpoint style). */
  subtitle?: string
  /** Full description for the provider option. */
  hint?: string
}

type SectionId = 'subscriptions' | 'experimental'

type Section = {
  id: SectionId
  titleKey: string
  subtitleKey: string
  tiles: ProviderTileOption[]
}

/** Stable subscription families shown first in the Magpie-style picker. */
const SUBSCRIPTION_IDS = new Set([
  'qoder-global',
  'qoder-cn',
  'workbuddy-global',
  'workbuddy-cn',
  'trae-cn',
])

const SUBSCRIPTION_ORDER = [
  'qoder-global',
  'qoder-cn',
  'workbuddy-global',
  'workbuddy-cn',
  'trae-cn',
]

function sortByKnownOrder(tiles: ProviderTileOption[], order: string[]) {
  const rank = new Map(order.map((id, index) => [id, index]))
  return [...tiles].sort((a, b) => {
    const left = rank.get(a.id) ?? Number.MAX_SAFE_INTEGER
    const right = rank.get(b.id) ?? Number.MAX_SAFE_INTEGER
    if (left !== right) return left - right
    return a.label.localeCompare(b.label)
  })
}

function matchesQuery(tile: ProviderTileOption, query: string) {
  if (!query) return true
  const haystack = `${tile.label} ${tile.subtitle || ''} ${tile.hint || ''} ${tile.provider} ${tile.id}`.toLowerCase()
  return haystack.includes(query)
}

export function ProviderTileWallSkeleton({ ariaLabel }: { ariaLabel: string }) {
  return (
    <div className="space-y-8" aria-busy="true" aria-label={ariaLabel}>
      {Array.from({ length: 2 }, (_, section) => (
        <div key={section} className="space-y-3">
          <div className="space-y-1.5">
            <Skeleton className="h-3 w-24 rounded-lg" />
            <Skeleton className="h-3 w-40 rounded-lg" />
          </div>
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            {Array.from({ length: section === 0 ? 5 : 6 }, (_, index) => (
              <Card key={index} className="flex flex-row items-center gap-3.5 rounded-xl bg-surface px-4 py-3.5">
                <Skeleton className="size-10 shrink-0 rounded-lg" />
                <div className="min-w-0 flex-1 space-y-1.5">
                  <Skeleton className="h-3.5 w-28 rounded-lg" />
                  <Skeleton className="h-3 w-36 rounded-lg" />
                </div>
              </Card>
            ))}
          </div>
        </div>
      ))}
    </div>
  )
}

function SectionBlock({
  title,
  subtitle,
  tiles,
  disabled,
  onSelect,
}: {
  title: string
  subtitle: string
  tiles: ProviderTileOption[]
  onSelect: (id: string) => void
  disabled?: boolean
}) {
  if (!tiles.length) return null
  return (
    <section className="space-y-3.5">
      <div className="space-y-0.5">
        <h3 className="text-[10px] font-semibold tracking-[0.12em] uppercase text-muted">{title}</h3>
        {subtitle ? <p className="text-caption leading-5 text-muted">{subtitle}</p> : null}
      </div>
      <ListBox
        aria-label={title}
        layout="grid"
        className="grid grid-cols-1 gap-3 p-1 sm:grid-cols-2"
        onAction={(key) => onSelect(String(key))}
      >
        {tiles.map((tile) => (
          <ListBox.Item
            key={tile.id}
            id={tile.id}
            textValue={tile.label}
            isDisabled={disabled}
            className="min-w-0 gap-3 rounded-xl bg-surface px-3.5 py-3 shadow-surface"
          >
            <ProviderMark provider={tile.provider} size={18} />
            <span className="min-w-0 flex-1" title={tile.hint || tile.subtitle || tile.label}>
              <span className="block truncate text-body font-medium">{tile.label}</span>
              {tile.subtitle && <span className="mt-0.5 block truncate text-caption text-muted">{tile.subtitle}</span>}
            </span>
          </ListBox.Item>
        ))}
      </ListBox>
    </section>
  )
}

export function ProviderTileWall({
  options,
  onSelect,
  disabled,
  empty,
  ariaLabel,
}: {
  options: ProviderTileOption[]
  onSelect: (id: string) => void
  disabled?: boolean
  empty?: ReactNode
  ariaLabel: string
}) {
  const { t } = useI18n()
  const [query, setQuery] = useState('')
  const normalized = query.trim().toLowerCase()

  const sections = useMemo(() => {
    const subscriptions = sortByKnownOrder(
      options.filter((tile) => SUBSCRIPTION_IDS.has(tile.id)),
      SUBSCRIPTION_ORDER,
    )
    const experimental = options
      .filter((tile) => !SUBSCRIPTION_IDS.has(tile.id))
      .sort((a, b) => a.label.localeCompare(b.label))

    const built: Section[] = [
      {
        id: 'subscriptions',
        titleKey: 'providerGroupSubscriptions',
        subtitleKey: 'providerGroupSubscriptionsHint',
        tiles: subscriptions.filter((tile) => matchesQuery(tile, normalized)),
      },
      {
        id: 'experimental',
        titleKey: 'providerGroupExperimental',
        subtitleKey: 'providerGroupExperimentalHint',
        tiles: experimental.filter((tile) => matchesQuery(tile, normalized)),
      },
    ]
    return built
  }, [normalized, options])

  const visibleCount = sections.reduce((sum, section) => sum + section.tiles.length, 0)

  return (
    <div className="space-y-8" role="group" aria-label={ariaLabel}>
      <SearchBar
        value={query}
        onChange={setQuery}
        placeholder={t('providerFindPlaceholder')}
        ariaLabel={t('providerFindPlaceholder')}
        className="max-w-sm"
      />
      {visibleCount === 0 ? (
        empty || <EmptyState>{t('providerFindEmpty')}</EmptyState>
      ) : (
        sections.map((section) => (
          <SectionBlock
            key={section.id}
            title={t(section.titleKey)}
            subtitle={t(section.subtitleKey)}
            tiles={section.tiles}
            onSelect={onSelect}
            disabled={disabled}
          />
        ))
      )}
    </div>
  )
}
