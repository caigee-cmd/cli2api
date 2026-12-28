import assert from 'node:assert/strict'
import { accountErrorPresentation, accountState, applyAccountStateEvent } from '../src/lib/account.ts'

function run(name: string, fn: () => void) {
  try {
    fn()
    console.log(`ok  ${name}`)
  } catch (error) {
    console.error(`FAIL ${name}`)
    throw error
  }
}

function baseAccount(overrides: Record<string, unknown> = {}) {
  return {
    id: 'acc-1',
    name: 'Account 1',
    provider: 'qoder',
    region: 'global',
    enabled: true,
    status: 'ready',
    ready: true,
    hot: false,
    runtime_state: 'ready',
    ...overrides,
  } as any
}

run('clearing a cooldown clears a stale persisted cooling status', () => {
  const cooling = baseAccount({
    status: 'cooling',
    ready: false,
    runtime_state: 'cooling',
    cooldown_until: new Date(Date.now() + 60_000).toISOString(),
    down_until: new Date(Date.now() + 60_000).toISOString(),
    last_error: 'rate limited',
    last_error_kind: 'rate_limit',
  })
  assert.equal(accountState(cooling), 'cooling')

  const next = applyAccountStateEvent(cooling, {
    account_id: 'acc-1',
    runtime_state: 'ready',
    ready: true,
    cooldown_until: '',
    upstream_down_until: '',
    gateway_down_until: '',
    last_error: '',
    last_kind: '',
  })
  assert.equal(next.status, 'ready')
  assert.equal(next.cooldown_until, null)
  assert.equal(next.down_until, undefined)
  assert.equal(next.last_error, '')
  assert.equal(next.last_error_kind, undefined)
  assert.equal(accountState(next), 'ready')
})

run('an active cooldown event keeps the account cooling', () => {
  const future = new Date(Date.now() + 60_000).toISOString()
  const next = applyAccountStateEvent(baseAccount(), {
    account_id: 'acc-1',
    runtime_state: 'cooling',
    ready: false,
    cooldown_until: future,
  })
  assert.equal(next.cooldown_until, future)
  assert.equal(next.down_until, future)
  assert.equal(accountState(next), 'cooling')
})

run('a model cooldown event marks only the affected model while the account stays ready', () => {
  const until = new Date(Date.now() + 60_000).toISOString()
  const next = applyAccountStateEvent(baseAccount({ ready: true }), {
    account_id: 'acc-1',
    runtime_state: 'ready',
    ready: true,
    cooldown_until: '',
    model_cooldowns: { 'hy4flash-free': until },
    model_cooldown_sources: { 'hy4flash-free': 'upstream' },
    last_error: 'rate limited',
    last_kind: 'rate_limit',
  })
  assert.equal(next.status, 'ready')
  assert.equal(accountState(next), 'ready')
  assert.deepEqual(next.model_cooldowns, { 'hy4flash-free': until })
  assert.deepEqual(next.model_cooldown_sources, { 'hy4flash-free': 'upstream' })
})

run('a model-scoped error stays a model warning and names the affected model', () => {
  const until = new Date(Date.now() + 60_000).toISOString()
  const presentation = accountErrorPresentation(baseAccount({
    last_error: 'rate limited', last_error_kind: 'rate_limit',
    model_cooldowns: { 'hy4flash-free': until },
  }))
  assert.deepEqual(presentation, { scope: 'model', models: ['hy4flash-free'] })
})

run('an expired model error is historical and no longer rendered as active', () => {
  const presentation = accountErrorPresentation(baseAccount({
    last_error: 'rate limited', last_error_kind: 'rate_limit',
    model_cooldowns: { 'hy4flash-free': new Date(Date.now() - 1_000).toISOString() },
  }))
  assert.equal(presentation, null)
})

run('an account cooldown keeps its last error account-scoped', () => {
  const presentation = accountErrorPresentation(baseAccount({
    status: 'cooling', ready: false,
    cooldown_until: new Date(Date.now() + 60_000).toISOString(),
    last_error: 'authentication failed', last_error_kind: 'auth',
  }))
  assert.deepEqual(presentation, { scope: 'account', models: [] })
})

run('an empty model cooldown snapshot clears stale model cooldowns', () => {
  const next = applyAccountStateEvent(baseAccount({
    model_cooldowns: { 'hy4flash-free': new Date(Date.now() + 60_000).toISOString() },
    model_cooldown_sources: { 'hy4flash-free': 'upstream' },
  }), {
    account_id: 'acc-1',
    runtime_state: 'ready',
    ready: true,
    model_cooldowns: null,
    model_cooldown_sources: null,
  })
  assert.equal(next.model_cooldowns, undefined)
  assert.equal(next.model_cooldown_sources, undefined)
})

run('cleared cooldown during startup does not report ready', () => {
  const next = applyAccountStateEvent(baseAccount({
    status: 'cooling',
    ready: false,
    cooldown_until: new Date(Date.now() + 60_000).toISOString(),
  }), {
    account_id: 'acc-1',
    runtime_state: 'starting',
    ready: false,
    cooldown_until: '',
  })
  assert.equal(next.status, 'starting')
  assert.notEqual(accountState(next), 'ready')
  assert.notEqual(accountState(next), 'hot')
})

run('cleared cooldown keeps a dead runtime state visible', () => {
  const next = applyAccountStateEvent(baseAccount({
    status: 'cooling',
    cooldown_until: new Date(Date.now() + 60_000).toISOString(),
  }), {
    account_id: 'acc-1',
    runtime_state: 'dead',
    ready: false,
    cooldown_until: '',
  })
  assert.equal(next.status, 'dead')
  assert.equal(accountState(next), 'dead')
})

run('an event with an active clock leaves a non-cooling status alone', () => {
  const future = new Date(Date.now() + 60_000).toISOString()
  const next = applyAccountStateEvent(baseAccount({ status: 'ready', quota: { exceeded: true } }), {
    account_id: 'acc-1',
    runtime_state: 'ready',
    ready: true,
    cooldown_until: future,
  })
  assert.equal(next.status, 'ready')
  assert.equal(accountState(next), 'quota_exhausted')
})

console.log('all accountState tests passed')
