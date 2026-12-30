import { CodeBlock, CodeBlockCopyButton, CodeBlockHeader } from '@/components/ui/CodeBlock'
import { useEffect, useMemo, useState } from 'react'
import { Disclosure, Spinner } from '@heroui/react'
import { CheckCircle, WarningCircle } from '@phosphor-icons/react'
import { useI18n } from '@/hooks/useI18n'
import type { ChatToolCall } from './types'

function statusLabel(status: ChatToolCall['status'], t: (key: string) => string) {
  if (status === 'running') return t('toolCallRunning')
  if (status === 'error') return t('toolCallError')
  return t('toolCallSuccess')
}

function StatusIcon({ status }: { status: ChatToolCall['status'] }) {
  if (status === 'running') return <Spinner size="sm" color="current" className="text-muted" />
  if (status === 'error') return <WarningCircle size={12} weight="fill" className="text-danger" />
  return <CheckCircle size={12} weight="fill" className="text-success" />
}

function prettyArgs(args: string) {
  if (!args.trim()) return ''
  try {
    return JSON.stringify(JSON.parse(args), null, 2)
  } catch {
    return args
  }
}

export function ToolCallCard({ call, forceOpen }: { call: ChatToolCall; forceOpen?: boolean }) {
  const { t } = useI18n()
  const [open, setOpen] = useState(call.status === 'error' || Boolean(forceOpen))
  const pretty = useMemo(() => prettyArgs(call.arguments || ''), [call.arguments])

  useEffect(() => {
    if (call.status === 'error') setOpen(true)
  }, [call.status])

  useEffect(() => {
    if (forceOpen) setOpen(true)
  }, [forceOpen])

  return (
    <Disclosure isExpanded={open} onExpandedChange={setOpen} className="overflow-hidden rounded-lg">
      <Disclosure.Trigger className="flex w-full items-center gap-2 px-2 py-1.5 text-left">
        <Disclosure.Indicator className="ms-0 size-3 text-muted" />
        <span className="mono min-w-0 flex-1 truncate text-caption font-medium text-foreground">
          {call.name || t('toolCallUntitled')}
        </span>
        <span className="inline-flex shrink-0 items-center gap-1 text-caption text-muted">
          <StatusIcon status={call.status} />
          {statusLabel(call.status, t)}
        </span>
      </Disclosure.Trigger>
      <Disclosure.Content>
        <div className="space-y-1.5 px-2 pb-2">
          <CodeBlockHeader>
            {t('toolCallArgs')}
            <CodeBlockCopyButton value={pretty} />
          </CodeBlockHeader>
          <CodeBlock className="max-h-40 rounded-lg bg-surface-secondary/80 px-2.5 py-2 leading-5 text-muted">
            {pretty || t('toolCallArgsEmpty')}
          </CodeBlock>
        </div>
      </Disclosure.Content>
    </Disclosure>
  )
}

export function ToolCallList({ calls }: { calls: ChatToolCall[] }) {
  const { t } = useI18n()
  const hasError = calls.some((call) => call.status === 'error')
  const anyRunning = calls.some((call) => call.status === 'running')
  const [groupOpen, setGroupOpen] = useState(hasError || anyRunning || calls.length === 1)

  useEffect(() => {
    if (hasError || anyRunning) setGroupOpen(true)
  }, [hasError, anyRunning])

  if (!calls.length) return null

  if (calls.length === 1) {
    return (
      <div className="rounded-xl bg-surface-secondary/70">
        <ToolCallCard call={calls[0]} forceOpen={calls[0].status === 'error'} />
      </div>
    )
  }

  return (
    <Disclosure isExpanded={groupOpen} onExpandedChange={setGroupOpen} className="overflow-hidden rounded-xl bg-surface-secondary/70">
      <Disclosure.Trigger className="flex w-full items-center gap-2 px-2.5 py-1.5 text-left text-caption text-muted">
        <Disclosure.Indicator className="ms-0 size-3" />
        <span className="min-w-0 flex-1 truncate font-medium text-foreground">
          {t('toolCallGroup', { n: calls.length })}
        </span>
        {anyRunning ? <Spinner size="sm" color="current" /> : null}
      </Disclosure.Trigger>
      <Disclosure.Content>
        <div className="space-y-0.5 border-t border-separator/40 px-0.5 py-1">
          {calls.map((call) => (
            <ToolCallCard key={`${call.index}-${call.id || call.name}`} call={call} />
          ))}
        </div>
      </Disclosure.Content>
    </Disclosure>
  )
}
