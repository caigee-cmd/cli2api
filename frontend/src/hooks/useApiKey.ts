import { createContext, useContext } from 'react'

const STORAGE_KEY = 'cli2api_key'

export type ApiKeyContextValue = {
  apiKey: string
  setApiKey: (value: string) => void
  signOut: () => void
}

export const ApiKeyContext = createContext<ApiKeyContextValue | null>(null)

export function readStoredValue() {
  try {
    return (localStorage.getItem(STORAGE_KEY) || '').trim()
  } catch {
    return ''
  }
}

export function writeStoredValue(value: string) {
  try {
    if (value) localStorage.setItem(STORAGE_KEY, value)
    else localStorage.removeItem(STORAGE_KEY)
  } catch {
    /* storage disabled: keep the in-memory session key */
  }
}

export function useApiKey() {
  const ctx = useContext(ApiKeyContext)
  if (!ctx) throw new Error('useApiKey must be used within ApiKeyProvider')
  return ctx
}

export function readStoredApiKey() {
  return readStoredValue()
}
