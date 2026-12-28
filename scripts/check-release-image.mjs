// Run with the Node runtime in the release image, or pass a directory with
// the same two Linux binaries to rehearse the checks without a Docker daemon.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { once } from 'node:events'
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { request } from 'node:http'
import { join, resolve } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { setTimeout as delay } from 'node:timers/promises'

const { EXPECTED_VERSION, EXPECTED_SHA } = process.env
assert.match(EXPECTED_VERSION, /^v\d+\.\d+\.\d+$/)
assert.match(EXPECTED_SHA, /^[0-9a-f]{40}$/)
const bin = resolve(process.argv[2] ?? '/app')
const root = mkdtempSync('/tmp/cli2api-check-')
const socketPath = join(root, 'updater.sock')
const status = join(root, 'status.json')
const key = join(root, 'master.key')
const data = join(root, 'data')
const legacy = join(root, 'legacy')
const children = new Set()

function launch(name, args, env = {}) {
  const proc = spawn(join(bin, name), args, {
    cwd: root,
    env: { PATH: process.env.PATH, HOME: root, ...env },
    stdio: ['ignore', 'inherit', 'inherit'],
  })
  children.add(proc)
  proc.once('exit', () => children.delete(proc))
  return proc
}

async function stop(proc) {
  const exited = once(proc, 'exit')
  assert.ok(proc.kill('SIGTERM'), 'Process exited before shutdown')
  const timer = setTimeout(() => proc.kill('SIGKILL'), 15000)
  try {
    assert.deepEqual(await exited, [0, null], 'Expected clean shutdown')
  } finally {
    clearTimeout(timer)
  }
}

function updater() {
  return launch('cli2api-updater', ['-socket', socketPath, '-status-file', status])
}

function server(dir) {
  return launch('qoder-api-proxy', [], {
    HOST: '127.0.0.1', PORT: '3010', UPDATE_SOCKET_PATH: socketPath,
    CLI2API_MASTER_KEY_FILE: key, CLI2API_MASTER_KEY_ID: 'ci-validate',
    CLI2API_READY_DRAIN_DELAY: '0', QODER_DATA_DIR: dir,
    QODER_RUNTIME_DIR: join(root, 'runtime'), QODER_HOME: join(root, 'home'),
  })
}

async function probe(path, body) {
  const address = path.startsWith('/v1/') ? { socketPath } : { host: '127.0.0.1', port: 3010 }
  const req = request({
    ...address, path, agent: false, signal: AbortSignal.timeout(4000),
    method: body ? 'POST' : 'GET', headers: body ? { 'Content-Type': 'application/json' } : {},
  })
  const response = once(req, 'response')
  req.end(body && JSON.stringify(body))
  const [res] = await response
  res.setEncoding('utf8')
  let text = ''
  for await (const chunk of res) text += chunk
  return { code: res.statusCode, type: res.headers['content-type'], text }
}

async function waitFor(proc, path, code) {
  const deadline = Date.now() + 45000
  while (Date.now() < deadline) {
    assert.ok(children.has(proc), `Process exited while waiting for ${path}`)
    try {
      const res = await probe(path)
      // Only retry maintenance while waiting for recovery. A premature 200
      // when the updater is untrusted is a failure, not a transient result.
      if (res.code !== 503 || code !== 200) {
        assert.equal(res.code, code, path)
        return JSON.parse(res.text)
      }
    } catch (err) {
      if (!['ECONNREFUSED', 'ENOENT'].includes(err.code)) throw err
    }
    await delay(200)
  }
  throw new Error(`Timed out waiting for ${path} HTTP ${code}`)
}

async function checkReady(proc, code = 200) {
  const body = await waitFor(proc, '/ready', code)
  assert.equal(body.version, EXPECTED_VERSION)
  assert.equal(body.commit, EXPECTED_SHA)
  assert.equal(body.ready, code === 200)
  if (code === 200) assert.equal(body.maintenance, false)
  else assert.equal(body.reason, 'maintenance')
}

try {
  writeFileSync(key, randomBytes(32), { mode: 0o600 })
  let host = updater()
  assert.equal((await waitFor(host, '/v1/status', 200)).state, 'idle')

  console.log('Fresh install and embedded console')
  let app = server(data)
  await checkReady(app)
  const page = await probe('/')
  assert.equal(page.code, 200)
  assert.match(page.type, /text\/html/)
  const entry = page.text.match(/src="(\/assets\/index-[\w-]+\.js)"/)
  assert.ok(entry, 'Missing console entry script')
  const script = await probe(entry[1])
  assert.equal(script.code, 200)
  assert.match(script.type, /javascript/)
  assert.ok(script.text.length > 0)
  await stop(app)

  console.log('Restart with the persisted database and migration evidence')
  const bootstrap = join(data, 'admin-key.txt')
  rmSync(bootstrap)
  app = server(data)
  await checkReady(app)
  assert.ok(!existsSync(bootstrap), 'Restart generated a new bootstrap key')
  await stop(app)

  console.log('Migrate a pre-migration database containing a synthetic secret')
  mkdirSync(legacy)
  const path = join(legacy, 'qoder.db')
  const fixture = new DatabaseSync(path)
  fixture.exec(`CREATE TABLE app_secrets (name TEXT PRIMARY KEY, value TEXT NOT NULL,
    created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
    INSERT INTO app_secrets VALUES ('ci_fixture', 'synthetic', datetime('now'), datetime('now'));`)
  fixture.close()
  app = server(legacy)
  await checkReady(app)
  await stop(app)
  const migrated = new DatabaseSync(path, { readOnly: true })
  const row = migrated.prepare("SELECT value FROM app_secrets WHERE name = 'ci_fixture'").get()
  migrated.close()
  assert.ok(row?.value.startsWith('v2.ci-validate.'), 'Legacy row was lost or not encrypted')

  console.log('Corrupt updater status: require maintenance, then explicit recovery')
  await stop(host)
  writeFileSync(status, 'NOT_JSON', { mode: 0o600 })
  host = updater()
  const state = await waitFor(host, '/v1/status', 200)
  assert.equal(state.state, 'unknown')
  assert.equal(state.recovery_reason, 'status_corrupt')
  app = server(data)
  await checkReady(app, 503)
  const recovery = await probe('/v1/recover', { action: 'mark_failed', confirm: true })
  assert.equal(recovery.code, 200)
  assert.equal(JSON.parse(recovery.text).state, 'failed')
  await checkReady(app)
  await stop(app)
  await stop(host)
  console.log(`Validated ${EXPECTED_VERSION} (${EXPECTED_SHA})`)
} finally {
  await Promise.all([...children].map(async proc => {
    const exited = once(proc, 'exit')
    if (proc.kill('SIGKILL')) await exited
  }))
  rmSync(root, { recursive: true, force: true })
}
