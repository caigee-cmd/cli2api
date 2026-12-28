import assert from 'node:assert/strict'
import {
  CONSOLE_API_VERSION,
  CONSOLE_API_VERSION_HEADER,
  isConsoleAPIPath,
  versionedApiPath,
} from '../src/api/version.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

run('console API version is explicit', () => {
  assert.equal(CONSOLE_API_VERSION, '1')
  assert.equal(CONSOLE_API_VERSION_HEADER, 'X-CLI2API-API-Version')
})

run('legacy console paths receive the v1 prefix', () => {
  assert.equal(versionedApiPath('/api/accounts?refresh=1'), '/api/v1/accounts?refresh=1')
  assert.equal(versionedApiPath('/api'), '/api/v1')
  assert.equal(versionedApiPath('/api/v1/accounts'), '/api/v1/accounts')
})

run('non-console paths stay unchanged', () => {
  assert.equal(versionedApiPath('/v1/models'), '/v1/models')
  assert.equal(versionedApiPath('/health'), '/health')
  assert.equal(isConsoleAPIPath('/api/events'), true)
  assert.equal(isConsoleAPIPath('/v1/chat/completions'), false)
})
