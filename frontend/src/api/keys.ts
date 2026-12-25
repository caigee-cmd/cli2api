import { api } from './client'

export type APIKeyRecord = {
  id: string
  name: string
  prefix: string
  providers: string[]
  enabled: boolean
  /** Deprecated compatibility field; no longer enforced by the gateway. */
  max_inflight?: number
  /** When true, /v1/models exposes only enabled logical model-pool IDs. */
  model_aggregation: boolean
  last_used_at?: string
  created_at: string
  updated_at: string
  copyable?: boolean
  secret?: string
  secret_once?: boolean
}

export type APIKeyInput = {
  name: string
  providers: string[]
  enabled?: boolean
  model_aggregation?: boolean
}

export type ConsoleKeyView = {
  prefix: string
  hint?: string
  rotated?: boolean
  secret?: string
}

export function fetchAPIKeys() {
  return api<{ object: string; data: APIKeyRecord[] }>('/api/keys')
}

export function createAPIKey(input: APIKeyInput) {
  return api<APIKeyRecord>('/api/keys', {
    method: 'POST',
    body: JSON.stringify(input),
  })
}

export function updateAPIKey(id: string, input: Partial<APIKeyInput>) {
  return api<APIKeyRecord>(`/api/keys/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: JSON.stringify(input),
  })
}

export function deleteAPIKey(id: string) {
  return api(`/api/keys/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

/** Reveals a stored client key after re-checking the console key server-side. */
export function revealAPIKey(id: string, consoleKey: string) {
  return api<{ secret: string }>('/api/keys/reveal', {
    method: 'POST',
    body: JSON.stringify({ id, console_key: consoleKey }),
  })
}

export function fetchConsoleKey() {
  return api<ConsoleKeyView>('/api/system/console-key')
}

export function rotateConsoleKey() {
  return api<ConsoleKeyView>('/api/system/console-key', {
    method: 'POST',
    body: JSON.stringify({ rotate: true }),
  })
}
