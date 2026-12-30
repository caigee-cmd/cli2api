import { CloseButton } from '@heroui/react'
import { FileText } from '@phosphor-icons/react'
import { Attachment, AttachmentContent, AttachmentDescription, AttachmentMedia, AttachmentTitle } from '@/components/ui/Attachment'
import { useI18n } from '@/hooks/useI18n'
import { formatBytes } from '@/lib/format'
import type { ChatAttachment } from './types'

export function ChatAttachments({ files, onRemove }: { files?: ChatAttachment[]; onRemove?: (id: string) => void }) {
  const { t } = useI18n()
  if (!files?.length) return null
  return (
    <div className={`flex flex-wrap gap-2 ${onRemove ? 'px-3 pt-3' : 'mt-2'}`}>
      {files.map((file) => (
        <Attachment key={file.id} size={onRemove ? 'sm' : 'xs'}>
          <AttachmentMedia variant={file.kind === 'image' ? 'image' : 'icon'}>
            {file.kind === 'image' && file.dataUrl ? <img src={file.dataUrl} alt="" /> : <FileText size={14} />}
          </AttachmentMedia>
          <AttachmentContent>
            <AttachmentTitle title={file.name}>{file.name}</AttachmentTitle>
            {onRemove && <AttachmentDescription>{formatBytes(file.size)}</AttachmentDescription>}
          </AttachmentContent>
          {onRemove && <CloseButton aria-label={`${t('chatAttachRemove')}: ${file.name}`} onPress={() => onRemove(file.id)} />}
        </Attachment>
      ))}
    </div>
  )
}
