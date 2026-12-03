// @vitest-environment node

import { createElement } from 'react'
import { renderToString } from 'react-dom/server'
import { expect, it } from 'vitest'
import { Ndb } from '../src/ndb.js'
import { NdbProvider, useSearch } from '../src/react.js'

function Todos() {
  const { rows, loading } = useSearch('todos', { query: { done: false } })

  return createElement('p', null, loading ? 'loading' : rows.length + ' rows')
}

it('renders on the server with no store: loading, and no read', () => {
  expect((globalThis as { indexedDB?: unknown }).indexedDB).toBeUndefined()

  const db = new Ndb('ssr')
  const html = renderToString(createElement(NdbProvider, { db }, createElement(Todos)))

  expect(html).toBe('<p>loading</p>')
})
