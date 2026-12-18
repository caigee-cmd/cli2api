import { CommandMark } from '@/components/CommandMark'
import { CodeArtsMark } from '@/components/CodeArtsMark'
import { CodexMark } from '@/components/CodexMark'
import { CustomMark } from '@/components/CustomMark'
import { DevinMark } from '@/components/DevinMark'
import { FreeMilkMark } from '@/components/FreeMilkMark'
import { DoubaoworkMark } from '@/components/DoubaoworkMark'
import { KiroMark } from '@/components/KiroMark'
import { KimiMark } from '@/components/KimiMark'
import { MiniMaxCodeMark } from '@/components/MiniMaxCodeMark'
import { MuseMark } from '@/components/MuseMark'
import { OpenCodeMark } from '@/components/OpenCodeMark'
import { QoderMark } from '@/components/QoderMark'
import { QwenworkMark } from '@/components/QwenworkMark'
import { TraeMark } from '@/components/TraeMark'
import { WorkBuddyMark } from '@/components/WorkBuddyMark'
import { ZhipuMark } from '@/components/ZhipuMark'

type Props = {
  provider?: string
  size?: number
  className?: string
}

/** Brand mark for an account provider; unknown values fall back to Qoder. */
export function ProviderMark({ provider, size = 16, className = '' }: Props) {
  const id = String(provider || '').toLowerCase()
  if (id === 'workbuddy') {
    return <WorkBuddyMark size={size} className={className} />
  }
  if (id === 'trae') {
    return <TraeMark size={size} className={className} />
  }
  if (id === 'devin') {
    return <DevinMark size={size} className={className} />
  }
  if (id === 'command') {
    return <CommandMark size={size} className={className} />
  }
  if (id === 'codex') {
    return <CodexMark size={size} className={className} />
  }
  if (id === 'zhipu') {
    return <ZhipuMark size={size} className={className} />
  }
  if (id === 'codearts') {
    return <CodeArtsMark size={size} className={className} />
  }
  if (id === 'qwenwork') {
    return <QwenworkMark size={size} className={className} />
  }
  if (id === 'kimi') {
    return <KimiMark size={size} className={className} />
  }
  if (id === 'kiro') {
    return <KiroMark size={size} className={className} />
  }
  if (id === 'meta' || id === 'muse') {
    return <MuseMark size={size} className={className} />
  }
  if (id === 'doubaowork') {
    return <DoubaoworkMark size={size} className={className} />
  }
  if (id === 'minimaxcode') {
    return <MiniMaxCodeMark size={size} className={className} />
  }
  if (id === 'opencode') {
    return <OpenCodeMark size={size} className={className} />
  }
  if (id === 'custom') {
    return <CustomMark size={size} className={className} />
  }
  if (id === 'freemilk') {
    return <FreeMilkMark size={size} className={className} />
  }
  if (id === 'deveco') {
    // DevEco Code is Huawei's own product family; the console shows the
    // Huawei Cloud CodeArts emblem instead of inventing a second mark.
    return <CodeArtsMark size={size} className={className} />
  }
  return <QoderMark size={size} className={className} />
}
