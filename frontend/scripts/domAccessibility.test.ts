import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { dirname, resolve } from 'node:path'

// DOM/ARIA and low-width layout regression checks for the console shell.
// Node has no DOM runtime in this repository, so these tests inspect the real
// rendered source components and design system rather than snapshotting mocks.
const here = dirname(fileURLToPath(import.meta.url))
const root = resolve(here, '..')
const repo = resolve(root, '..')
const read = (path) => readFileSync(resolve(root, path), 'utf8')
const readRepo = (path) => readFileSync(resolve(repo, path), 'utf8')

const appLayout = read('src/components/layout/AppLayout.tsx')
const appHeader = read('src/components/layout/AppHeader.tsx')
const appSidebar = read('src/components/layout/AppSidebar.tsx')
const indexCss = read('src/index.css')
const design = readRepo('docs/DESIGN.md')

assert.match(appLayout, /<main\b/, 'AppLayout must keep one semantic main landmark')
assert.equal((appLayout.match(/<main\b/g) || []).length, 1, 'console must have one main landmark')

// Every icon-only header button must carry an accessible name.
let iconButtons = 0
for (const match of appHeader.matchAll(/<Button\b/g)) {
  const snippet = appHeader.slice(match.index, match.index + 600)
  if (!/isIconOnly/.test(snippet)) continue
  iconButtons += 1
  assert.match(snippet, /aria-label=/, `icon-only header button ${iconButtons - 1} must expose aria-label`)
}
assert.ok(iconButtons >= 5, 'expected icon-only header buttons')
assert.match(appHeader, /<h1\b/, 'app header must own the page heading')
assert.match(appHeader, /status-dot/, 'app header must expose a status indicator')
assert.match(appHeader, /aria-label=/, 'status header controls must be named')

// Low-width layout: the menu trigger must be labelled, the sidebar must be
// reachable at narrow widths, and the shell must prevent horizontal page overflow.
assert.match(appHeader, /className="lg:hidden"[^>]*aria-label=|aria-label=[^>]*className="lg:hidden"/, 'mobile menu trigger must be labelled')
assert.match(appSidebar, /fixed|translate-x|drawer|mobileOpen/, 'sidebar must support mobile drawer state')
assert.match(appLayout, /min-w-0/, 'layout must allow flex children to shrink at narrow widths')
assert.match(indexCss, /overflow-x:\s*hidden|overflow-x:\s*clip/, 'console shell must prevent horizontal page overflow')

// Error state: every toast must expose a live-region role; errors are alerts.
const toaster = read('src/components/motion/Toaster.tsx')
assert.match(toaster, /aria-live="(?:polite|assertive)"/, 'Toaster must expose a live region')
assert.match(toaster, /role=\{item\.type === 'error' \? 'alert' : 'status'\}/, 'error toasts must use role=alert')

// Key operations must stay labelled: API key form, account actions and update actions.
const keysPage = read('src/pages/KeysPage.tsx')
assert.match(keysPage, /aria-label=|Form\.Label|<label/, 'API key page must label its controls')
const systemPage = read('src/pages/SystemPage.tsx')
assert.match(systemPage, /update|Update/, 'system page must expose update controls')
assert.match(systemPage, /aria-|label|Button/, 'update controls must remain accessible')

// Design-system regression: no emoji in operator-facing copy and no purple AI chrome.
assert.doesNotMatch(appHeader, /\p{Emoji_Presentation}/u, 'header copy must not include emoji')
assert.doesNotMatch(appHeader, /purple|violet|indigo/i, 'header must not use purple AI chrome')
assert.match(design, /HeroUI|heroUI/i, 'console must continue to use the documented HeroUI design system')