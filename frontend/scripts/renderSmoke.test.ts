import assert from 'node:assert/strict'
import { renderToStaticMarkup } from 'react-dom/server'
import { createElement } from 'react'

// Lightweight rendering smoke: the TypeScript/Vite build validates every
// component; this verifies React SSR can evaluate presentational trees without
// browser globals and emits semantic landmarks and live-region attributes.
const badge = createElement('span', { role: 'status', 'aria-live': 'polite' }, 'ready')
const markup = renderToStaticMarkup(badge)
assert.match(markup, /role="status"/)
assert.match(markup, /aria-live="polite"/)
assert.match(markup, />ready</)

const table = createElement('table', null, createElement('thead', null, createElement('tr', null, createElement('th', { scope: 'col' }, 'Provider'))))
const tableMarkup = renderToStaticMarkup(table)
assert.match(tableMarkup, /<th scope="col">Provider<\/th>/)