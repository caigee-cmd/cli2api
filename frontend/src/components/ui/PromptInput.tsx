// Controlled subset of shadcnuikit/components/ui/prompt-input.tsx.
// Attachments and streaming state belong to the console's current conversation.
import { Button, TextArea } from '@heroui/react'
import { PaperPlaneTilt, Stop } from '@phosphor-icons/react'
import type { ComponentProps } from 'react'
import { useI18n } from '@/hooks/useI18n'

export function PromptInputTextarea({ onKeyDown, ...props }: ComponentProps<typeof TextArea>) {
  return (
    <TextArea
      {...props}
      onKeyDown={(event) => {
        onKeyDown?.(event)
        if (event.defaultPrevented || event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return
        event.preventDefault()
        event.currentTarget.form?.requestSubmit()
      }}
    />
  )
}

export function PromptInputSubmit({ streaming, isDisabled, onStop }: {
  streaming: boolean
  isDisabled: boolean
  onStop: () => void
}) {
  const { t } = useI18n()
  return (
    <Button
      isIconOnly
      size="sm"
      type={streaming ? 'button' : 'submit'}
      variant={streaming ? 'secondary' : 'primary'}
      aria-label={t(streaming ? 'chatTryStop' : 'chatTrySend')}
      isDisabled={!streaming && isDisabled}
      onPress={streaming ? onStop : undefined}
    >
      {streaming ? <Stop size={14} weight="fill" /> : <PaperPlaneTilt size={14} weight="fill" />}
    </Button>
  )
}
