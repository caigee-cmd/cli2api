import assert from 'node:assert/strict'
import { createServer } from 'node:http'
import { existsSync, readFileSync } from 'node:fs'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import AxeBuilder from '@axe-core/playwright'
import { chromium } from 'playwright'

// Real browser regression gate: serves the built console and a local mock API,
// then asserts DOM landmarks, ARIA correctness, low-width layout, error states,
// and the login/key-entry flows on Chromium.
const here = dirname(fileURLToPath(import.meta.url))
const frontend = resolve(here, '..')
const dist = join(frontend, 'dist')
const mime = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.webp': 'image/webp',
  '.woff2': 'font/woff2',
  '.json': 'application/json; charset=utf-8',
}
let summary = {
  worker: { ok: true, account_count: 2, hot_count: 1, in_flight: 0 },
  proxy: { ok: true },
  version: '0.0.0-test',
}
let unauthorizedOverview = false

const server = createServer((req, res) => {
  const url = new URL(req.url || '/', 'http://127.0.0.1')
  const apiPath = url.pathname.startsWith('/api/v1/') ? '/api/' + url.pathname.slice('/api/v1/'.length) : url.pathname
  if (apiPath.startsWith('/api/')) {
    const bearer = (req.headers.authorization || '').replace(/^Bearer\s+/i, '')
    if (apiPath === '/api/overview/summary') {
      if (unauthorizedOverview && bearer !== 'valid-console-key' && req.headers['x-api-key'] !== 'valid-console-key') {
        res.writeHead(401, { 'content-type': 'application/json' })
        res.end(JSON.stringify({ error: 'unauthorized' }))
        return
      }
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify(summary))
      return
    }
    if (apiPath === '/api/live') {
      res.writeHead(200, { 'content-type': 'application/json' })
      res.end(JSON.stringify({ selecting: [], bound: [], completions: [] }))
      return
    }
    res.writeHead(200, { 'content-type': 'application/json' })
    res.end(JSON.stringify({ items: [], total: 0 }))
    return
  }
  const requested = url.pathname === '/' ? '/index.html' : url.pathname
  const file = join(dist, requested)
  if (!file.startsWith(dist)) {
    res.writeHead(403).end()
    return
  }
  try {
    const body = readFileSync(file)
    res.writeHead(200, { 'content-type': mime[extname(file)] || 'application/octet-stream' })
    res.end(body)
  } catch {
    res.writeHead(200, { 'content-type': mime['.html'] })
    res.end(readFileSync(join(dist, 'index.html')))
  }
})

await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
const port = server.address().port
const origin = `http://127.0.0.1:${port}`
  if (!existsSync(join(dist, 'index.html'))) {
    throw new Error('browser gate requires built frontend/dist; run npm run build or npm run sync first')
  }
const browser = await chromium.launch({ headless: true })

async function axe(page, label) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze()
  const violations = results.violations.map((v) => `${v.id}: ${v.nodes.map((n) => `${n.target.join(' ')} (${(n.html || '').slice(0, 160)})`).join(', ')}`)
  assert.deepEqual(violations, [], `${label} ARIA/DOM violations: ${violations.join('; ')}`)
}

async function assertNoHorizontalOverflow(page, label) {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)
  assert.ok(overflow <= 1, `${label} horizontal overflow = ${overflow}px`)
}

try {
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 } })
  const page = await context.newPage()
  const errors = []
  page.on('pageerror', (error) => errors.push(error.message))

  await page.goto(`${origin}/login`, { waitUntil: 'networkidle' })
  await page.locator('main').waitFor()
  assert.equal(await page.locator('main').count(), 1, 'login must expose one main landmark')
  assert.equal(await page.locator('h1').count(), 0, 'login must not invent a duplicate h1')
  assert.equal(await page.getByRole('textbox', { name: /console api key|控制台 api 密钥|api key/i }).count(), 0)
  await axe(page, 'login desktop')

  // Empty submission shows an inline error alert (error state accessibility).
  await page.getByRole('button', { name: /sign in|continue|登录|进入/i }).click()
  await page.getByRole('alert').waitFor()
  await axe(page, 'login error state')

  // Invalid key shows a rejection error and never enters the console.
  unauthorizedOverview = true
  page.on('request', (r) => { if (r.url().includes('/api/')) process.stderr.write('REQ ' + r.method() + ' ' + r.url() + '\n') })
  await page.locator('#console-password').fill('wrong-console-key')
  await page.locator('#console-password').press('Tab')
  const wrongResp = page.waitForResponse((r) => r.url().includes('/api/'))
  await page.locator('#console-password').press('Enter')
  await wrongResp
  await page.getByRole('alert').waitFor()
  assert.ok(page.url().endsWith('/login'), 'invalid key must stay on login')
  await axe(page, 'login invalid key')

  // Valid key opens the authenticated console shell.
  await page.locator('#console-password').fill('valid-console-key')
  await page.locator('#console-password').press('Tab')
  const validResp = page.waitForResponse((r) => r.url().includes('/api/'))
  await page.locator('#console-password').press('Enter')
  await validResp
  await page.waitForURL((url) => !url.pathname.endsWith('/login'), { timeout: 10000 })
  await page.getByRole('main').waitFor()
  assert.ok(!page.url().endsWith('/login'), 'valid key must reach the console')
  assert.equal(await page.locator('main').count(), 1, 'console must expose one main landmark')
  assert.equal(await page.locator('h1').count(), 1, 'console header must own one h1')
  assert.equal(await page.getByRole('button', { name: /^menu$/i }).count(), 0, 'desktop menu trigger is hidden')
  await assertNoHorizontalOverflow(page, 'console desktop')
  await axe(page, 'console desktop')

  // Low-width layout: labelled menu trigger opens the drawer, no overflow.
  await page.setViewportSize({ width: 375, height: 812 })
  const menu = page.getByRole('button', { name: /^(menu|菜单)$/i })
  await menu.waitFor({ state: 'visible' })
  await menu.click()
  await page.getByRole('dialog').waitFor({ state: 'visible' })
  await page.waitForTimeout(350)
  await assertNoHorizontalOverflow(page, 'console mobile drawer')
  await axe(page, 'console mobile drawer')
  await page.keyboard.press('Escape')
  await page.getByRole('dialog').waitFor({ state: 'hidden' })
  await assertNoHorizontalOverflow(page, 'console mobile')
  await axe(page, 'console mobile')

  // Keys page: critical operation controls are labelled and accessible.
  await page.goto(`${origin}/keys`, { waitUntil: 'networkidle' })
  await page.getByRole('main').waitFor()
  await assertNoHorizontalOverflow(page, 'keys mobile')
  await axe(page, 'keys mobile')

  // Accounts page: account creation entry and refresh controls are labelled.
  await page.goto(`${origin}/accounts`, { waitUntil: 'networkidle' })
  await page.getByRole('main').waitFor()
  await assertNoHorizontalOverflow(page, 'accounts mobile')
  await axe(page, 'accounts mobile')

  // System page: update controls are present and accessible.
  await page.goto(`${origin}/system`, { waitUntil: 'networkidle' })
  await page.getByRole('main').waitFor()
  await assertNoHorizontalOverflow(page, 'system mobile')
  await axe(page, 'system mobile')

  assert.deepEqual(errors, [], `browser page errors: ${errors.join('; ')}`)
  await context.close()
} finally {
  await browser.close()
  await new Promise((resolve) => server.close(resolve))
}
