import { useEffect, useMemo, useState, type ReactNode } from 'react'
import { ApiKeyContext, readStoredValue, writeStoredValue, type ApiKeyContextValue } from './useApiKey'

export function ApiKeyProvider({ children }: { children: ReactNode }) {
  const [apiKey, setApiKeyState] = useState(readStoredValue)

  useEffect(() => {
    // Another tab signing in, rotating, or signing out updates the shared key.
    const onStorage = (event: StorageEvent) => {
      if (event.key === null || event.key === 'cli2api_key') setApiKeyState(readStoredValue())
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
