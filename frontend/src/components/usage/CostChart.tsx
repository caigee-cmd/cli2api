import { useMemo } from 'react'
import {
  Area,
  AreaChart,
  CartesianGrid,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from 'recharts'
import type { CostSeriesPoint, ModelCost } from '@/api/usage'
import { formatCNY, formatCompact, formatCredits } from '@/lib/format'

export type CostChartMetric = 'credits' | 'tokens' | 'cost'

// Stacked bands need distinct, sober hues. The chart tokens give eight
// theme-aware slots so provider stacks do not wrap onto the same colour.
const SERIES_COLORS = [
  'var(--chart-1)', 'var(--chart-2)', 'var(--chart-3)', 'var(--chart-4)',
  'var(--chart-5)', 'var(--chart-6)', 'var(--chart-7)', 'var(--chart-8)',
]

function bucketLabel(value: string, daily: boolean, lang: 'en' | 'zh') {
  const date = new Date(value)
  if (!Number.isFinite(date.getTime())) return ''
  return new Intl.DateTimeFormat(lang === 'zh' ? 'zh-CN' : 'en-US', daily
    ? { month: 'short', day: 'numeric' }
    : { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }).format(date)
}

function seriesValues(point: CostSeriesPoint, metric: CostChartMetric, byProvider: boolean): Record<string, number> {
  if (metric === 'credits') return byProvider ? (point.per_provider_credits ?? {}) : (point.per_model_credits ?? {})
  if (metric === 'tokens') return point.per_model_tokens ?? {}
  return point.per_model ?? {}
}

function formatMetric(value: number, metric: CostChartMetric) {
  if (metric === 'cost') return formatCNY(value)
  if (metric === 'tokens') return formatCompact(value)
  return formatCredits(value)
}

function formatAxis(value: number, metric: CostChartMetric) {
  if (metric === 'cost') return `¥${value >= 10 ? Math.round(value) : Number(value.toFixed(1))}`
  if (metric === 'tokens') return formatCompact(value)
  return formatCredits(value)
}

type ChartRow = { at: string } & Record<string, string | number>

function CostTooltip({
  active,
  payload,
  label,
  daily,
  lang,
  ordered,
  labels,
  totalLabel,
  metric,
  showTotal = true,
}: {
  active?: boolean
  payload?: Array<{ dataKey: string; value: number }>
  label?: string
  daily: boolean
  lang: 'en' | 'zh'
  ordered: string[]
  labels: Record<string, string>
  totalLabel: string
  metric: CostChartMetric
  showTotal?: boolean
}) {
  if (!active || !payload?.length) return null
  const rows = payload.filter((item) => (item.value ?? 0) > 0).sort((a, b) => b.value - a.value)
  const total = payload.reduce((sum, item) => sum + (item.value ?? 0), 0)
  return (
    <div className="rounded-xl bg-overlay px-3 py-2 text-caption text-overlay-foreground shadow-overlay">
      <div className="mono text-muted">{bucketLabel(String(label), daily, lang)}</div>
      <div className="mt-1.5 grid gap-1">
        {rows.map((item) => (
          <div key={item.dataKey} className="flex items-center justify-between gap-6">
            <span className="inline-flex items-center gap-1.5">
              <span className="size-1.5 rounded-full" style={{ background: SERIES_COLORS[ordered.indexOf(item.dataKey) % SERIES_COLORS.length] }} />
              {labels[item.dataKey] || item.dataKey}
            </span>
            <span className="mono font-medium">{formatMetric(item.value, metric)}</span>
          </div>
        ))}
        {showTotal ? (
          <div className="flex items-center justify-between gap-6 border-t border-separator pt-1">
            <span className="text-muted">{totalLabel}</span>
            <span className="mono font-medium">{formatMetric(total, metric)}</span>
          </div>
        ) : null}
      </div>
    </div>
  )
}

export function CostChart({
  series,
  models,
  providers = [],
  lang,
  emptyLabel,
  totalLabel,
  metric = 'credits',
}: {
  series: CostSeriesPoint[]
  models: ModelCost[]
  /** Serving providers, used to stack credits by provider instead of model. */
  providers?: Array<{ id: string; label: string }>
  lang: 'en' | 'zh'
  emptyLabel: string
  totalLabel: string
  metric?: CostChartMetric
}) {
  const byProvider = metric === 'credits' && providers.length > 0
  const ordered = useMemo(
    () => (byProvider ? providers.map((provider) => provider.id) : models.map((model) => model.id)),
    [byProvider, providers, models],
  )
  const labels = useMemo(() => {
    const map: Record<string, string> = {}
    if (byProvider) {
      for (const provider of providers) map[provider.id] = provider.label
    } else {
      for (const model of models) map[model.id] = model.label
    }
    return map
  }, [byProvider, providers, models])
  const data = useMemo<ChartRow[]>(() => series.map((point) => {
    const values = seriesValues(point, metric, byProvider)
    const row: ChartRow = { at: point.at }
    for (const id of ordered) {
      const raw = Number(values[id] ?? 0)
      row[id] = metric === 'tokens' ? raw : Number(raw.toFixed(4))
    }
    return row
  }), [series, ordered, metric, byProvider])
  const peak = Math.max(0, ...data.map((row) => ordered.reduce((sum, id) => sum + Number(row[id] ?? 0), 0)))
  const hasValues = peak > 0
  const span = data.length > 1 ? Date.parse(data[data.length - 1].at) - Date.parse(data[0].at) : 0
  const daily = span > 48 * 60 * 60 * 1000

  if (!series.length || !hasValues) {
    return (
      <div className="grid min-h-56 place-items-center px-6 py-12 text-center text-sm text-muted">
        {emptyLabel}
      </div>
    )
  }

  return (
    <div className="min-w-0">
      <div className="h-72 w-full">
        <ResponsiveContainer width="100%" height="100%">
          <AreaChart data={data} margin={{ top: 8, right: 8, bottom: 0, left: 0 }}>
            <defs>
              {ordered.map((id, index) => {
                const gradientID = `cost-${metric}-${id.replace(/[^a-zA-Z0-9_-]/g, '_')}`
                return (
                  <linearGradient key={id} id={gradientID} x1="0" y1="0" x2="0" y2="1">
                    <stop offset="0%" stopColor={SERIES_COLORS[index % SERIES_COLORS.length]} stopOpacity={0.32} />
                    <stop offset="100%" stopColor={SERIES_COLORS[index % SERIES_COLORS.length]} stopOpacity={0.04} />
                  </linearGradient>
                )
              })}
            </defs>
            <CartesianGrid vertical={false} stroke="var(--separator)" strokeDasharray="3 6" />
            <XAxis
              dataKey="at"
              tickLine={false}
              axisLine={false}
              minTickGap={28}
              tick={{ fill: 'var(--muted)', fontSize: 10, fontFamily: 'var(--font-mono)' }}
              tickFormatter={(value: string) => bucketLabel(value, daily, lang)}
            />
            <YAxis
              width={52}
              tickLine={false}
              axisLine={false}
              tick={{ fill: 'var(--muted)', fontSize: 10, fontFamily: 'var(--font-mono)' }}
              tickFormatter={(value: number) => formatAxis(value, metric)}
            />
            <Tooltip
              cursor={{ stroke: 'var(--border)', strokeDasharray: '3 3' }}
              content={<CostTooltip
                daily={daily}
                lang={lang}
                ordered={ordered}
                labels={labels}
                totalLabel={totalLabel}
                metric={metric}
                showTotal={!(byProvider && providers.length > 1)}
              />}
            />
            {ordered.map((id, index) => (
              <Area
                key={id}
                type="monotone"
                dataKey={id}
                stackId="usage"
                stroke={SERIES_COLORS[index % SERIES_COLORS.length]}
                strokeWidth={1.5}
                fill={`url(#cost-${metric}-${id.replace(/[^a-zA-Z0-9_-]/g, '_')})`}
                isAnimationActive={false}
                dot={false}
                activeDot={{ r: 3, strokeWidth: 1.2 }}
              />
            ))}
          </AreaChart>
        </ResponsiveContainer>
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1 text-[10px] text-muted">
        {ordered.map((id, index) => (
          <span key={id} className="inline-flex items-center gap-1.5">
            <span className="size-1.5 rounded-full" style={{ background: SERIES_COLORS[index % SERIES_COLORS.length] }} />
            {labels[id] || id}
          </span>
        ))}
      </div>
    </div>
  )
}
