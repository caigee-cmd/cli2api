import { createContext, useContext } from 'react'
import type { SystemUpdateInfo } from '@/api/system'

export type SystemUpdateController = {
  info: SystemUpdateInfo | null
  loading: boolean
  checking: boolean
  submitting: boolean
  sourceBusy: boolean
  error: string
  setError: (value: string) => void
  reloadIn: number | null
  load: (force?: boolean, quiet?: boolean) => Promise<void>
  elapsed: number
  readyToApply: boolean
  busy: boolean
  justUpdated: boolean
  targetVersion: string
  newerThanPrepared: boolean
  updateStateText: string
  canPrepare: boolean
  canApply: boolean
  canCancel: boolean
  canRollback: boolean
  primaryLabel: string
  statusHint: string
  prepareUpdate: () => Promise<void>
  confirmUpdate: () => Promise<void>
  cancelPreparedUpdate: () => Promise<void>
  rollbackTo: (version: string) => Promise<void>
  changeSource: (source: string) => Promise<void>
}

export const SystemUpdateContext = createContext<SystemUpdateController | null>(null)

export function useSystemUpdate(): SystemUpdateController {
  const ctx = useContext(SystemUpdateContext)
  if (!ctx) throw new Error('useSystemUpdate must be used within SystemUpdateProvider')
  return ctx
}
