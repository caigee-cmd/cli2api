import { useEffect, useState } from 'react'
import { Alert, Button, Chip, Form, Input, Modal, NumberField } from '@heroui/react'
import { X } from '@phosphor-icons/react/dist/csr/X'
import { fetchUsageQuery, saveUsageQuery } from '@/api/overview'
import { ProviderMark } from '@/components/ProviderMark'
import { UsageQueryFields } from '@/components/account/UsageQueryFields'
import { emptyUsageQuery, usageQueryPayload } from '@/components/account/usageQuery'
import { AvailabilityScheduleFields } from '@/components/account/AvailabilityScheduleFields'
import { draftFromAccount, schedulePayload, validateSchedule, type AvailabilityScheduleDraft } from '@/components/account/availabilitySchedule'
import { FormRow } from '@/components/ui/FormRow'
import { CompactSwitch } from '@/components/ui/CompactSwitch'
import type { AccountRow } from '@/lib/account'
import { accountProviderLabel, isCustomProvider } from '@/lib/provider'

type Translate = (key: string, vars?: Record<string, string | number>) => string

type Props = {
  account: AccountRow | null
  busy: boolean
  t: Translate
  onClose: () => void
  onSave: (input: {
    name: string
    max_inflight: number
    priority: number
    proxy_url: string
    no_cooldown: boolean
    available_start: string
    available_end: string
    available_timezone: string
    available_days: string
  }) => Promise<void>
}

export function EditAccountModal({ account, busy, t, onClose, onSave }: Props) {
  const [name, setName] = useState(account?.name || '')
  const [maxInFlight, setMaxInFlight] = useState<number>(account?.max_inflight ?? 4)
  const [priority, setPriority] = useState<number>(account?.priority ?? 50)
  const [proxyUrl, setProxyUrl] = useState(account?.proxy_url || '')
  const [noCooldown, setNoCooldown] = useState(Boolean(account?.no_cooldown))
  const [schedule, setSchedule] = useState<AvailabilityScheduleDraft>(() => draftFromAccount(account))
  const [usage, setUsage] = useState(emptyUsageQuery)
  const [error, setError] = useState('')
  const custom = isCustomProvider(account?.provider)

  const title = t('editAccountTitle', { name: account?.name || account?.id || '' })
  const provider = account ? accountProviderLabel(account.provider, account.region, t) : ''

  useEffect(() => {
    if (!account || !isCustomProvider(account.provider)) return
    let cancel = false
    fetchUsageQuery(account.id).then((view) => {
      if (cancel) return
      setUsage({
        template: view.template || 'off',
        script: view.script || '',
        accessToken: '',
        userID: view.user_id || '',
        timeout: view.timeout_seconds || 10,
      })
    }).catch((err) => {
      if (!cancel) setError(err instanceof Error ? err.message : String(err))
    })
    return () => { cancel = true }
  }, [account])

  async function submit(event?: { preventDefault(): void }) {
    event?.preventDefault()
    const trimmed = name.trim()
    if (!trimmed) {
      setError(t('accountNameRequired'))
      return
    }
    if (!Number.isInteger(maxInFlight) || maxInFlight < 1 || maxInFlight > 32) {
      setError(t('maxInflightInvalid'))
      return
    }
    if (!Number.isInteger(priority) || priority < 1 || priority > 100) {
      setError(t('priorityInvalid'))
      return
    }
    if (custom && usage.template === 'custom' && !usage.script.trim()) {
      setError(t('customUsageScript'))
      return
    }
    const scheduleError = validateSchedule(schedule, t)
    if (scheduleError) {
      setError(scheduleError)
      return
    }
    setError('')
    try {
      if (custom && account) await saveUsageQuery(account.id, usageQueryPayload(usage))
      await onSave({
        name: trimmed,
        max_inflight: maxInFlight,
        priority,
        proxy_url: proxyUrl.trim(),
        no_cooldown: noCooldown,
        ...schedulePayload(schedule),
      })
      onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  return (
    <Modal.Root isOpen={Boolean(account)} onOpenChange={(next: boolean) => { if (!next && !busy) onClose() }}>
      <Modal.Backdrop variant="blur">
        <Modal.Container placement="center" size="lg" scroll="inside">
          <Modal.Dialog className="w-full sm:w-[42rem] sm:max-w-[calc(100vw-2rem)]">
            <Modal.Header className="items-start justify-between gap-4 px-6 pt-6">
              <div className="min-w-0">
                <Modal.Heading className="text-section font-semibold">{title}</Modal.Heading>
                <p className="mt-1.5 text-body font-normal leading-6 text-muted">{t('editAccountHint')}</p>
                {account ? (
                  <div className="mt-3 flex flex-wrap items-center gap-2">
                    <Chip size="sm" variant="soft">
                      <span className="flex items-center gap-1.5">
                        <ProviderMark provider={account.provider} size={14} />
                        <span>{provider}</span>
                      </span>
                    </Chip>
                    <span className="mono text-caption text-muted">{account.id}</span>
                  </div>
                ) : null}
              </div>
              <Modal.CloseTrigger isDisabled={busy} aria-label={t('close')} className="grid size-9 shrink-0 place-items-center rounded-lg text-muted hover:bg-surface-secondary">
                <X size={18} />
              </Modal.CloseTrigger>
            </Modal.Header>
            <Modal.Body className="px-6 pb-2 pt-1">
              {error ? (
                <Alert status="danger" className="mb-4">
                  <Alert.Indicator />
                  <Alert.Content>
                    <Alert.Title>{error}</Alert.Title>
                  </Alert.Content>
                </Alert>
              ) : null}
              <Form className="space-y-4" onSubmit={(event) => void submit(event)}>
                <FormRow label={t('accountName')}>
                  <Input
                    value={name}
                    onChange={(event) => setName(event.target.value)}
                    placeholder={t('wizardNamePh')}
                    aria-label={t('accountName')}
                    disabled={busy}
                    autoFocus
                  />
                </FormRow>
                <FormRow label={t('maxInflight')} hint={t('maxInflightHint')}>
                  <NumberField
                    value={maxInFlight}
                    onChange={(value) => setMaxInFlight(value ?? 4)}
                    minValue={1}
                    maxValue={32}
                    isDisabled={busy}
                    isRequired
                  >
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input aria-label={t('maxInflight')} />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>
                </FormRow>
                <FormRow label={t('proxyUrl')} hint={t('accountProxyUrlHint')}>
                  <Input
                    value={proxyUrl}
                    onChange={(event) => setProxyUrl(event.target.value)}
                    placeholder={account?.inherited_proxy_url || t('proxyUrlPlaceholder')}
                    aria-label={t('proxyUrl')}
                    disabled={busy}
                  />
                </FormRow>
                {custom ? (
                  <div className="space-y-2">
                    <span className="text-body font-medium text-muted">{t('customUsage')}</span>
                    <UsageQueryFields draft={usage} onChange={setUsage} t={t} disabled={busy} />
                  </div>
                ) : null}
                <FormRow label={t('priority')} hint={t('priorityHint')}>
                  <NumberField
                    value={priority}
                    onChange={(value) => setPriority(value ?? 50)}
                    minValue={1}
                    maxValue={100}
                    isDisabled={busy}
                    isRequired
                  >
                    <NumberField.Group>
                      <NumberField.DecrementButton />
                      <NumberField.Input aria-label={t('priority')} />
                      <NumberField.IncrementButton />
                    </NumberField.Group>
                  </NumberField>
                </FormRow>
                <FormRow label={t('noCooldown')} hint={t('noCooldownHint')}>
                  <CompactSwitch
                    isSelected={noCooldown}
                    isDisabled={busy}
                    ariaLabel={t('noCooldown')}
                    onChange={setNoCooldown}
                  />
                </FormRow>
                <AvailabilityScheduleFields value={schedule} onChange={setSchedule} t={t} disabled={busy} />
              </Form>
            </Modal.Body>
            <Modal.Footer className="justify-end gap-2 px-6 pb-6">
              <Button variant="ghost" isDisabled={busy} onPress={onClose}>{t('cancel')}</Button>
              <Button isPending={busy} onPress={() => void submit()}>{t('save')}</Button>
            </Modal.Footer>
          </Modal.Dialog>
        </Modal.Container>
      </Modal.Backdrop>
    </Modal.Root>
  )
}
