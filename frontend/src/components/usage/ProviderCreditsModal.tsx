import { Button, Modal } from '@heroui/react'
import { X } from '@phosphor-icons/react/dist/csr/X'
import { ProviderMark } from '@/components/ProviderMark'
import { formatCompact, formatCredits } from '@/lib/format'
import { accountProviderFamilyLabel } from '@/lib/provider'

type Translate = (key: string, vars?: Record<string, string | number>) => string

export type ProviderCreditRow = {
  provider: string
  requests: number
  tokens: number
  credits: number
}

type Props = {
  isOpen: boolean
  onClose: () => void
  modelLabel: string
  rows: ProviderCreditRow[]
  t: Translate
}

/**
 * Per-model quota drill-down. A model id can be served by several providers
 * whose credit/token rates differ, so the model-level total is meaningless;
 * this lists each provider's own consumption instead.
 */
export function ProviderCreditsModal({ isOpen, onClose, modelLabel, rows, t }: Props) {
  return (
    <Modal.Root isOpen={isOpen} onOpenChange={(open: boolean) => { if (!open) onClose() }}>
      <Modal.Backdrop variant="blur">
        <Modal.Container placement="center" size="md" scroll="inside" className="mx-3 w-full max-w-[min(100%,30rem)] sm:mx-0">
          <Modal.Dialog>
            <Modal.Header className="items-start justify-between gap-4 px-6 pt-6">
              <div className="min-w-0">
                <Modal.Heading className="text-section font-semibold">
                  {t('usageProviderCreditsTitle', { model: modelLabel })}
                </Modal.Heading>
                <p className="mt-1 text-caption leading-5 text-muted">{t('usageProviderCreditsHint')}</p>
              </div>
              <Modal.CloseTrigger
                aria-label={t('close')}
                className="grid size-8 shrink-0 place-items-center rounded-lg text-muted transition-colors hover:bg-surface-secondary hover:text-foreground"
              >
                <X size={16} />
              </Modal.CloseTrigger>
            </Modal.Header>
            <Modal.Body className="space-y-2 px-6 pb-2">
              <div className="grid grid-cols-[minmax(0,1fr)_auto] gap-2 text-caption text-muted">
                <span>{t('usageProviderCreditsProvider')}</span>
                <span className="text-right">{t('usageColCredits')}</span>
              </div>
              {rows.map((row) => {
                const label = row.provider === '(unknown)'
                  ? t('statsUnknown')
                  : accountProviderFamilyLabel(row.provider, t)
                return (
                  <div key={row.provider} className="rounded-xl border border-separator px-3.5 py-3">
                    <div className="flex items-center justify-between gap-3">
                      <span className="inline-flex min-w-0 items-center gap-2">
                        {row.provider === '(unknown)' ? null : <ProviderMark provider={row.provider} size={16} />}
                        <span className="truncate text-body font-medium text-foreground" title={row.provider}>{label}</span>
                      </span>
                      <span className="mono shrink-0 text-body font-semibold text-foreground">{formatCredits(row.credits)}</span>
                    </div>
                    <div className="mono mt-1.5 flex flex-wrap gap-x-3 gap-y-0.5 text-caption text-muted">
                      <span>{t('usageProviderCreditsRequests', { n: formatCompact(row.requests) })}</span>
                      <span>{t('usageProviderCreditsTokens', { n: formatCompact(row.tokens) })}</span>
                    </div>
                  </div>
                )
              })}
            </Modal.Body>
            <Modal.Footer className="justify-end px-6 pb-6">
              <Button size="sm" variant="ghost" onPress={onClose}>{t('close')}</Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>
    </Modal.Root>
  )
}
