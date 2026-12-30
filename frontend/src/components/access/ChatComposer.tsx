import type { ReactNode } from 'react'
import { Form, Label, ListBox, Select } from '@heroui/react'
import { Plus } from '@phosphor-icons/react'
import { FileUpload } from '@/components/ui/FileUpload'
import { PromptInputSubmit, PromptInputTextarea } from '@/components/ui/PromptInput'
import { useI18n } from '@/hooks/useI18n'
import { toast } from '@/lib/toast'
import { ChatAttachments } from './ChatAttachments'
import type { ChatAttachment } from './types'
import { IMAGE_ATTACHMENT_MIMES, TEXT_ATTACHMENT_EXTS, attachmentExt } from './types'

async function readAttachment(file: File): Promise<ChatAttachment | null> {
  const ext = attachmentExt(file.name)
  const mime = file.type || 'application/octet-stream'
  const id = `${file.name}-${file.size}-${file.lastModified}-${Math.random().toString(36).slice(2, 8)}`
  if (IMAGE_ATTACHMENT_MIMES.has(mime) || ['png', 'jpg', 'jpeg', 'gif', 'webp'].includes(ext)) {
    const dataUrl = await new Promise<string>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(String(reader.result || ''))
      reader.onerror = () => reject(reader.error || new Error('read failed'))
      reader.readAsDataURL(file)
    })
    return { id, name: file.name, mime, kind: 'image', dataUrl, size: file.size }
  }
  if (TEXT_ATTACHMENT_EXTS.has(ext) || mime.startsWith('text/') || mime === 'application/json') {
    const text = await file.text()
    return { id, name: file.name, mime, kind: 'text', text, size: file.size }
  }
  return null
}

export type ComposerOption = {
  id: string
  textValue: string
  label: string
  hint?: string
  icon?: ReactNode
}

export function CompactSelect({
  ariaLabel,
  value,
  onChange,
  placeholder,
  isDisabled,
  options,
  className,
  tone = 'default',
}: {
  ariaLabel: string
  value: string
  onChange: (value: string) => void
  placeholder?: string
  isDisabled?: boolean
  options: ComposerOption[]
  className?: string
  tone?: 'default' | 'muted'
}) {
  const selected = options.find((option) => option.id === value)
  const triggerTone =
    tone === 'muted'
      ? 'text-muted hover:text-foreground'
      : 'text-foreground'
  return (
    <Select
      className={className ?? 'w-auto max-w-[11rem] min-w-0'}
      aria-label={ariaLabel}
      value={value || null}
      placeholder={placeholder}
      isDisabled={isDisabled}
      onChange={(next) => {
        if (typeof next === 'string' && next) onChange(next)
      }}
    >
      <Select.Trigger
        className={`h-8 min-h-8 gap-1 rounded-[10px] border-0 bg-transparent px-2.5 shadow-none items-center hover:bg-surface-secondary/80 data-[focus-visible=true]:bg-surface-secondary/80 ${triggerTone}`}
      >
        <Select.Value className="min-w-0 truncate text-caption font-medium">
          {({ defaultChildren, isPlaceholder }) => {
            if (isPlaceholder || !selected) return defaultChildren
            return (
              <span className="flex min-w-0 items-center gap-1">
                {selected.icon ? <span className="grid size-3.5 shrink-0 place-items-center opacity-80">{selected.icon}</span> : null}
                <span className="truncate">{selected.label}</span>
              </span>
            )
          }}
        </Select.Value>
        <Select.Indicator className="size-2.5 opacity-50" />
      </Select.Trigger>
      <Select.Popover placement="top end" className="max-h-72 min-w-48">
        <ListBox>
          {options.map((option) => (
            <ListBox.Item key={option.id} id={option.id} textValue={option.textValue} className="gap-2">
              {option.icon ? <span className="grid size-5 shrink-0 place-items-center">{option.icon}</span> : null}
              <div className="min-w-0 flex-1">
                <Label className="block truncate text-caption">{option.label}</Label>
                {option.hint ? <span className="block truncate text-caption text-muted">{option.hint}</span> : null}
              </div>
              <ListBox.ItemIndicator />
            </ListBox.Item>
          ))}
        </ListBox>
      </Select.Popover>
    </Select>
  )
}

export function ChatComposer({
  value,
  onChange,
  attachments,
  onAttachmentsChange,
  disabled,
  streaming,
  canSend,
  onSend,
  onStop,
  accountValue,
  onAccountChange,
  accountOptions,
  modelValue,
  onModelChange,
  modelOptions,
  modelsLoading,
}: {
  value: string
  onChange: (value: string) => void
  attachments: ChatAttachment[]
  onAttachmentsChange: (next: ChatAttachment[]) => void
  disabled?: boolean
  streaming: boolean
  canSend: boolean
  onSend: () => void
  onStop: () => void
  accountValue: string
  onAccountChange: (value: string) => void
  accountOptions: ComposerOption[]
  modelValue: string
  onModelChange: (value: string) => void
  modelOptions: ComposerOption[]
  modelsLoading?: boolean
}) {
  const { t } = useI18n()

  async function onPickFiles(files: File[]) {
    const accepted: ChatAttachment[] = []
    const rejected: string[] = []
    for (const file of files) {
      try {
        const item = await readAttachment(file)
        if (item) accepted.push(item)
        else rejected.push(file.name)
      } catch {
        rejected.push(file.name)
      }
    }
    if (accepted.length) onAttachmentsChange([...attachments, ...accepted])
    if (rejected.length) {
      toast({ type: 'error', title: t('chatAttachUnsupported', { names: rejected.join(', ') }) })
    }
  }

  return (
    <div className="access-composer px-3 pb-3 pt-2.5 sm:px-4 sm:pb-3.5 sm:pt-3">
      <Form
        className="access-composer-well gap-0 overflow-hidden rounded-2xl"
        onSubmit={(event) => {
          event.preventDefault()
          if (canSend && !disabled && !streaming) onSend()
        }}
      >
        <ChatAttachments files={attachments} onRemove={(id) => onAttachmentsChange(attachments.filter((item) => item.id !== id))} />

        <PromptInputTextarea
          fullWidth
          rows={3}
          className="min-h-20 resize-none border-0 bg-transparent px-3.5 py-3 text-body leading-[1.65] shadow-none focus-visible:ring-0"
          value={value}
          onChange={(event) => onChange(event.target.value)}
          placeholder={t('promptPlaceholder')}
          aria-label={t('prompt')}
          disabled={disabled || streaming}
        />

        <div className="flex items-center gap-0.5 px-2 pb-2 pt-0.5">
          <FileUpload
            multiple
            accept=".txt,.md,.json,.csv,.yml,.yaml,.toml,.xml,.html,.css,.js,.jsx,.ts,.tsx,.py,.go,.rs,.sh,.sql,.png,.jpg,.jpeg,.gif,.webp,text/*,image/png,image/jpeg,image/gif,image/webp,application/json"
            onFilesAdded={onPickFiles}
            isIconOnly
            label={t('chatAttach')}
            icon={<Plus size={15} />}
            isDisabled={disabled || streaming}
          />

          <div className="min-w-0 flex-1" />

          <CompactSelect
            ariaLabel={t('account')}
            value={accountValue}
            onChange={onAccountChange}
            options={accountOptions}
            isDisabled={disabled || streaming}
            tone="muted"
            className="w-auto max-w-[8.5rem] min-w-0"
          />
          <CompactSelect
            ariaLabel={t('model')}
            value={modelValue}
            onChange={onModelChange}
            placeholder={modelsLoading ? t('requesting') : t('model')}
            options={modelOptions}
            isDisabled={disabled || streaming || modelsLoading || !modelOptions.length}
            className="w-auto max-w-[10.5rem] min-w-0"
          />

          <PromptInputSubmit streaming={streaming} isDisabled={!canSend || Boolean(disabled)} onStop={onStop} />
        </div>
      </Form>
      <p className="mt-1 px-1 text-caption leading-4 text-muted/65">{t('chatTryHelper')}</p>
    </div>
  )
}
