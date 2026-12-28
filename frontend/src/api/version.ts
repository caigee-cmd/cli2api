export const CONSOLE_API_VERSION = '1'
export const CONSOLE_API_VERSION_HEADER = 'X-CLI2API-API-Version'
export const CONSOLE_API_VERSION_PREFIX = `/api/v${CONSOLE_API_VERSION}`

export function isConsoleAPIPath(path: string): boolean {
  return path === '/api' || path.startsWith('/api/')
}

/** Route legacy console calls through the explicit versioned prefix. */
export function versionedApiPath(path: string): string {
  if (path === CONSOLE_API_VERSION_PREFIX || path.startsWith(`${CONSOLE_API_VERSION_PREFIX}/`)) return path
  if (path === '/api') return CONSOLE_API_VERSION_PREFIX
  if (path.startsWith('/api/')) return `${CONSOLE_API_VERSION_PREFIX}${path.slice(4)}`
  return path
}
