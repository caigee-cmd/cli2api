import { useCallback, useEffect, useState } from 'react'
import { Navigate, useNavigate } from 'react-router-dom'
import { Button, Card, Chip, Table } from '@heroui/react'
import { ArrowUp } from '@phosphor-icons/react/dist/csr/ArrowUp'
import { Plus } from '@phosphor-icons/react/dist/csr/Plus'
import { TrashSimple } from '@phosphor-icons/react/dist/csr/TrashSimple'
import {
  deleteAggregation,
  fetchAggregations,
  updateAggregation,
  type AggregationRecord,
} from '@/api/modelPools'
import { fetchSystemSettings, updateSystemSettings, type SystemSettings } from '@/api/system'
import { CompactSwitch } from '@/components/ui/CompactSwitch'
import { ConfirmDialog } from '@/components/ui/ConfirmDialog'
import { EmptyPanel } from '@/components/ui/EmptyPanel'
import { PageAlert } from '@/components/ui/PageAlert'
import { SkeletonBlock } from '@/components/ui/PageSkeletons'
import { useCrossProviderPool } from '@/hooks/useCrossProviderPool'
import { useI18n } from '@/hooks/useI18n'
import { toast } from '@/lib/toast'

type TFunc = (key: string, vars?: Record<string, string | number>) => string

function strategyLabel(value: string, t: TFunc): string {
  return t(`modelPoolStrategy_${value}`)
}

export function ModelPoolPage() {
  const { t } = useI18n()
  const navigate = useNavigate()
  const { enabled, loading: poolLoading } = useCrossProviderPool()
  const [aggregations, setAggregations] = useState<AggregationRecord[]>([])
  const [settings, setSettings] = useState<SystemSettings | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [overrideBusy, setOverrideBusy] = useState(false)
  const [deleteTarget, setDeleteTarget] = useState<AggregationRecord | null>(null)
  const [deleteBusy, setDeleteBusy] = useState(false)

  const load = useCallback(async () => {
    setLoading(true)
    try {
      const [aggResult, system] = await Promise.all([fetchAggregations(), fetchSystemSettings()])
      setAggregations(aggResult.data || [])
      setSettings(system)
      setError('')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    if (!enabled || poolLoading) return
    void load()
  }, [enabled, poolLoading, load])

  async function toggleOverride(next: boolean) {
    const previous = settings?.aggregation_strategy_override ?? false
    setSettings((current) => current ? { ...current, aggregation_strategy_override: next } : current)
    setOverrideBusy(true)
    try {
      setSettings(await updateSystemSettings({ aggregation_strategy_override: next }))
      toast({ type: 'success', title: t('modelPoolSaved') })
    } catch (err) {
      setSettings((current) => current ? { ...current, aggregation_strategy_override: previous } : current)
      toast({ type: 'error', title: err instanceof Error ? err.message : String(err) })
    } finally {
      setOverrideBusy(false)
    }
  }

  async function toggleEnabled(agg: AggregationRecord, next: boolean) {
    const previous = agg.enabled
    setAggregations((current) => current.map((item) => item.id === agg.id ? { ...item, enabled: next } : item))
    try {
      const updated = await updateAggregation(agg.id, { enabled: next })
      setAggregations((current) => current.map((item) => item.id === agg.id ? updated : item))
      toast({ type: 'success', title: t('modelPoolSaved') })
    } catch (err) {
      setAggregations((current) => current.map((item) => item.id === agg.id ? { ...item, enabled: previous } : item))
      toast({ type: 'error', title: err instanceof Error ? err.message : String(err) })
    }
  }

  async function confirmDelete() {
    if (!deleteTarget) return
    setDeleteBusy(true)
    try {
      await deleteAggregation(deleteTarget.id)
      setAggregations((current) => current.filter((item) => item.id !== deleteTarget.id))
      toast({ type: 'success', title: t('modelPoolDeleted') })
      setDeleteTarget(null)
    } catch (err) {
      toast({ type: 'error', title: err instanceof Error ? err.message : String(err) })
    } finally {
      setDeleteBusy(false)
    }
  }

  if (poolLoading) return <SkeletonBlock className="h-64 w-full rounded-xl" />
  if (!enabled) return <Navigate to="/" replace />

  const overrideOn = Boolean(settings?.aggregation_strategy_override)

  return (
    <div className="space-y-6">
      <section className="flex flex-wrap items-center justify-end gap-4 pb-4">
        <Button onPress={() => navigate('/model-pool/new')}>
          <Plus size={16} />{t('modelPoolCreate')}
        </Button>
      </section>

      {error ? <PageAlert status="danger" title={error} /> : null}

      <Card className="p-5">
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="min-w-0 max-w-2xl">
            <h2 className="text-body font-semibold">{t('modelPoolStrategyOverrideTitle')}</h2>
            <p className="mt-1 text-caption leading-5 text-muted">{t('modelPoolStrategyOverrideHint')}</p>
            <p className="mt-2 text-caption text-muted">
              {t('modelPoolStrategyOverrideGlobal', { strategy: strategyLabel(settings?.routing_strategy || 'weighted-round-robin', t) })}
            </p>
          </div>
          <div className="flex items-center gap-3">
            <CompactSwitch
              isSelected={overrideOn}
              ariaLabel={t('modelPoolStrategyOverrideTitle')}
              onChange={(value) => void toggleOverride(value)}
              isDisabled={overrideBusy || !settings}
            />
            <span className="text-caption font-medium text-foreground">
              {overrideOn ? t('enabled') : t('disabled')}
            </span>
          </div>
        </div>
      </Card>

      <Card className="overflow-hidden">
        {loading ? (
          <div className="space-y-3 p-5"><SkeletonBlock className="h-10 w-full" /><SkeletonBlock className="h-10 w-full" /><SkeletonBlock className="h-10 w-full" /></div>
        ) : aggregations.length === 0 ? (
          <EmptyPanel title={t('modelPoolEmpty')} hint={t('modelPoolEmptyHint')} icon={<ArrowUp size={28} />} />
        ) : (
          <Table>
            <Table.ScrollContainer>
              <Table.Content aria-label={t('modelPoolTitle')}>
                <Table.Header>
                  <Table.Column isRowHeader>{t('modelPoolColName')}</Table.Column>
                  <Table.Column>{t('modelPoolColStrategy')}</Table.Column>
                  <Table.Column>{t('modelPoolColMembers')}</Table.Column>
                  <Table.Column>{t('modelPoolColFailover')}</Table.Column>
                  <Table.Column>{t('modelPoolColEnabled')}</Table.Column>
                  <Table.Column>{t('modelPoolColActions')}</Table.Column>
                </Table.Header>
                <Table.Body>
                  {aggregations.map((agg) => (
                    <Table.Row key={agg.id}>
                      <Table.Cell>
                        <div className="min-w-0">
                          <div className="mono font-medium">{agg.id}</div>
                          <div className="truncate text-caption text-muted">{agg.name}</div>
                        </div>
                      </Table.Cell>
                      <Table.Cell>
                        <Chip size="sm" variant="soft">
                          {overrideOn
                            ? strategyLabel(agg.strategy, t)
                            : t('modelPoolStrategyUsesGlobal', { strategy: strategyLabel(settings?.routing_strategy || 'weighted-round-robin', t) })}
                        </Chip>
                      </Table.Cell>
                      <Table.Cell><span className="mono text-caption">{agg.members.length}</span></Table.Cell>
                      <Table.Cell>
                        <span className="text-caption text-muted">
                          {agg.allow_fallbacks ? (agg.max_attempts > 0 ? t('modelPoolFailoverOn', { count: agg.max_attempts }) : t('modelPoolFailoverOnAll')) : t('modelPoolFailoverOff')}
                        </span>
                      </Table.Cell>
                      <Table.Cell>
                        <CompactSwitch isSelected={agg.enabled} ariaLabel={`${t('modelPoolColEnabled')} ${agg.id}`} onChange={(value) => void toggleEnabled(agg, value)} />
                      </Table.Cell>
                      <Table.Cell>
                        <div className="flex items-center gap-1">
                          <Button size="sm" variant="ghost" onPress={() => navigate(`/model-pool/${agg.id}`)}>{t('edit')}</Button>
                          <Button isIconOnly size="sm" variant="ghost" aria-label={t('delete')} onPress={() => setDeleteTarget(agg)}><TrashSimple size={16} /></Button>
                        </div>
                      </Table.Cell>
                    </Table.Row>
                  ))}
                </Table.Body>
              </Table.Content>
            </Table.ScrollContainer>
          </Table>
        )}
      </Card>

      <ConfirmDialog
        isOpen={Boolean(deleteTarget)}
        title={t('modelPoolDeleteTitle')}
        description={deleteTarget ? t('modelPoolDeleteDesc', { name: deleteTarget.name }) : ''}
        confirmLabel={t('delete')}
        cancelLabel={t('cancel')}
        closeLabel={t('close')}
        isPending={deleteBusy}
        onClose={() => setDeleteTarget(null)}
        onConfirm={() => void confirmDelete()}
      />
    </div>
  )
}
