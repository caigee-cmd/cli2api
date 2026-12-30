import { readStoredApiKey } from '@/hooks/useApiKey'
import { CONSOLE_API_VERSION, CONSOLE_API_VERSION_HEADER, isConsoleAPIPath, versionedApiPath } from './version'

export { CONSOLE_API_VERSION, CONSOLE_API_VERSION_HEADER, versionedApiPath } from './version'

export class ApiError extends Error {
  status: number
  code?: string
  requestId?: string

  constructor(message: string, status: number, code?: string, requestId?: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.requestId = requestId
  }
}

export function isUnauthorized(err: unknown) {
  if (err instanceof ApiError) return err.status === 401 || err.code === 'invalid_api_key'
  const msg = err instanceof Error ? err.message : String(err || '')
  return /invalid_api_key|unauthorized|Missing\/invalid API key/i.test(msg)
}

/** Authenticated fetch for console APIs and streaming endpoints. */
export async function apiFetch(path: string, opts: RequestInit = {}, keyOverride?: string): Promise<Response> {
  const headers = new Headers(opts.headers || {})
  if (opts.body && !(opts.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  if (isConsoleAPIPath(path)) headers.set(CONSOLE_API_VERSION_HEADER, CONSOLE_API_VERSION)
  const key = (keyOverride ?? readStoredApiKey()).trim()
  if (key && !headers.has('Authorization')) {
    headers.set('Authorization', `Bearer ${key}`)
  }
  return fetch(versionedApiPath(path), { ...opts, headers })
}

export async function api<T = any>(path: string, opts: RequestInit = {}, keyOverride?: string): Promise<T> {
  let res: Response
  try {
    res = await apiFetch(path, opts, keyOverride)
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') throw err
    const detail = err instanceof Error ? err.message : String(err || '')
    throw new ApiError(detail ? `network error: ${detail}` : 'network error', 0)
  }
  return readAPIResponse<T>(res)
}

export async function readAPIResponse<T>(res: Response): Promise<T> {
  const text = await res.text()
  let data: any
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    data = text
  }
  if (!res.ok) {
    const raw = typeof data === 'string' ? data : text
    const looksHTML = /<!doctype html|<html[\s>]/i.test(raw)
    const msg = data?.error?.message || data?.message || (looksHTML ? `${res.status} ${res.statusText}` : (raw || res.statusText))
    throw new ApiError(msg, res.status, data?.error?.code, res.headers.get('X-Request-Id') || undefined)
  }
  return data as T
}
