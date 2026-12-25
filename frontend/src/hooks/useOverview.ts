import { createContext, useContext } from 'react'
import type { Overview } from '@/api/types'

export type RefreshOptions = {
  silent?: boolean
}

export type OverviewContextValue = {
  overview: Overview | null
  loading: boolean
  error: string | null
  refresh: (keyOverride?: string, options?: RefreshOptions) => Promise<Overview>
  setOverview: (next: Overview | null) => void
}

export const OverviewContext = createContext<OverviewContextValue | null>(null)

export function useOverview() {
  const ctx = useContext(OverviewContext)
  if (!ctx) throw new Error('useOverview must be used within OverviewProvider')
  return ctx
}
