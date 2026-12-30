// Plain-text surface, header and copy action adapted from shadcnuikit/components/ui/code-block.tsx.
import { useEffect, useState, type ComponentProps } from 'react'
import { Button, cn } from '@heroui/react'
import { CopyIcon } from '@/components/motion/CopyIcon'
import { useI18n } from '@/hooks/useI18n'
import { copyText } from '@/lib/clipboard'
import { toast } from '@/lib/toast'

export function CodeBlock({ className, children, ...props }: ComponentProps<'pre'>) {
  return (
    <pre
      dir="ltr"
      data-slot="code-block"
      className={cn('mono w-full min-w-0 max-w-full overflow-auto whitespace-pre-wrap break-words text-caption leading-6', className)}
      {...props}
    >
      <code>{children}</code>
    </pre>
  )
}

export function CodeBlockHeader({ className, ...props }: ComponentProps<'div'>) {
  return <div data-slot="code-block-header" className={cn('flex min-h-9 shrink-0 items-center justify-between gap-2 text-caption font-medium text-muted', className)} {...props} />
}

type CopyProps = Pick<ComponentProps<typeof Button>, 'isIconOnly' | 'size' | 'variant' | 'className'> & {
  value: string
  label?: string
}

export function CodeBlockCopyButton({ value, label, isIconOnly, size = 'sm', variant = 'ghost', className }: CopyProps) {
  const { t } = useI18n()
  const [copied, setCopied] = useState(false)
  const text = copied ? t('copied') : label ?? t('copy')
  useEffect(() => {
    if (!copied) return
    const id = window.setTimeout(() => setCopied(false), 1200)
    return () => window.clearTimeout(id)
  }, [copied])

  async function copy() {
    const ok = await copyText(value)
    setCopied(ok)
    if (!ok) toast({ type: 'error', title: t('keysCopyFailed') })
  }

  return (
    <Button
      size={size}
      variant={variant}
      className={className}
      isIconOnly={isIconOnly}
      aria-label={isIconOnly ? text : undefined}
      data-slot="code-block-copy"
      isDisabled={!value}
      onPress={() => void copy()}
    >
      <CopyIcon copied={copied} />
      {!isIconOnly && text}
    </Button>
  )
}
