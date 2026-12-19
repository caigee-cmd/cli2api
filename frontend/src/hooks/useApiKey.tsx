import { createContext, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'

const STORAGE_KEY = 'cli2api_key'

type ApiKeyContextValue = {
  apiKey: string
  setApiKey: (value: string) => void
  signOut: () => void
}

const ApiKeyContext = createContext<ApiKeyContextValue | null>(null)

function readStoredValue() {
  try {
    return (localStorage.getItem(STORAGE_KEY) || '').trim()
  } catch {
    return ''
  }
}

function writeStoredValue(value: string) {
  try {
    if (value) localStorage.setItem(STORAGE_KEY, value)
    else localStorage.removeItem(STORAGE_KEY)
  } catch {
    /* storage disabled: keep the in-memory session key */
  }
}

export function ApiKeyProvider({ children }: { children: ReactNode }) {
  const [apiKey, setApiKeyState] = useState(readStoredValue)

  useEffect(() => {
    // Another tab signing in, rotating, or signing out updates the shared key.
    const onStorage = (event: StorageEvent) => {
      if (event.key === null || event.key === STORAGE_KEY) setApiKeyState(readStoredValue())
    }
    window.addEventListener('storage', onStorage)
    return () => window.removeEventListener('storage', onStorage)
  }, [])

  const value = useMemo<ApiKeyContextValue>(() => ({
    apiKey,
    setApiKey: (next) => {
      const normalized = String(next || '').trim()
      writeStoredValue(normalized)
      setApiKeyState(normalized)
    },
    signOut: () => {
      writeStoredValue('')
      setApiKeyState('')
    },
  }), [apiKey])

  return <ApiKeyContext.Provider value={value}>{children}</ApiKeyContext.Provider>
}

export function useApiKey() {
  const ctx = useContext(ApiKeyContext)
  if (!ctx) throw new Error('useApiKey must be used within ApiKeyProvider')
  return ctx
}

export function readStoredApiKey() {
  return readStoredValue()
}