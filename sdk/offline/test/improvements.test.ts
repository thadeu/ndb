// @vitest-environment happy-dom

import { DatabaseSync } from 'node:sqlite'
import { act, cleanup, render, screen } from '@testing-library/react'
import { IDBKeyRange, indexedDB } from 'fake-indexeddb'
import { createElement } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { IndexedDbStore } from '@/indexeddb'
import { MemoryStore } from '@/memory'
import { Ndb } from '@/ndb'
import { NdbProvider, useDoc, useSearch } from '@/react'
import { NdbError } from '@/errors'
import { dbName, nodeSqlite, sqliteFile, stores } from './stores.js'

afterEach(cleanup)

const idb = () => new IndexedDbStore({ indexedDB, IDBKeyRange })

describe('indexeddb with two connections', () => {
  it('lets another connection delete the database, then opens again', async () => {
    const name = dbName()
    const tab1 = new Ndb(name, { store: idb(), broadcast: false })
    const tab2 = new Ndb(name, { store: idb(), broadcast: false })

    await tab1.collection('c').insert({ _id: '1' })
    await tab2.collection('c').count()

    const destroyed = tab2.destroy().then(() => 'done')
    const late = new Promise((r) => setTimeout(() => r('blocked'), 1000))

    expect(await Promise.race([destroyed, late])).toBe('done')
    expect(await tab1.collection('c').count()).toBe(0)
    await tab1.close()
  })
})

describe('indexeddb: more on two connections', () => {
  it('writes and finds by index after the other connection deleted the database', async () => {
    const name = dbName()
    const tab1 = new Ndb(name, { store: idb(), broadcast: false })
    const tab2 = new Ndb(name, { store: idb(), broadcast: false })
    const def = { indexes: ['status'] }

    await tab1.collection('c', def).insert({ _id: '1', status: 'open' })
    await tab2.collection('c', def).count()
    await tab2.destroy()

    await tab1.collection('c', def).insert({ _id: '2', status: 'open' })

    expect((await tab1.collection('c', def).search({ query: { status: 'open' } })).rows.map((r) => r._id)).toEqual(['2'])
    await tab1.close()
  })

  it('opens again after close, with the data', async () => {
    const db = new Ndb(dbName(), { store: idb(), broadcast: false })

    await db.collection('c').insert({ _id: '1' })
    await db.close()

    expect(await db.collection('c').get('1')).toMatchObject({ _id: '1' })
    await db.close()
  })
})

describe('changes between tabs', () => {
  async function twoTabs() {
    const name = dbName()
    const tab1 = new Ndb(name, { store: idb() })
    const tab2 = new Ndb(name, { store: idb() })

    await tab1.collection('notes').count()
    await tab2.collection('notes').count()

    return { tab1, tab2, done: () => Promise.all([tab1.close(), tab2.close()]) }
  }

  const big = 'x'.repeat(100_000)

  it('gives the full document to the watchers of the tab that wrote it', async () => {
    const { tab1, done } = await twoTabs()
    const seen = vi.fn()

    tab1.collection('notes').watch(null, seen)
    await tab1.collection('notes').insert({ _id: 'n1', text: big })

    expect(seen.mock.calls[0]![0].doc.text).toHaveLength(100_000)
    await done()
  })

  it('sends the delete of a big document to a filtered watcher, with no doc', async () => {
    const { tab1, tab2, done } = await twoTabs()
    const seen = vi.fn()

    await tab1.collection('notes').insert({ _id: 'n1', kind: 'big', text: big })
    tab2.collection('notes').watch({ kind: 'big' }, seen)
    await tab1.collection('notes').delete('n1')

    await vi.waitFor(() => expect(seen).toHaveBeenCalledTimes(1))
    expect(seen.mock.calls[0]![0]).toMatchObject({ op: 'delete', _id: 'n1' })
    expect(seen.mock.calls[0]![0].doc).toBeUndefined()
    await done()
  })

  it('does not call a filtered watcher when the big document read from the store does not match', async () => {
    const { tab1, tab2, done } = await twoTabs()
    const seen = vi.fn()
    const all = vi.fn()

    await tab1.collection('notes').insert({ _id: 'n1', kind: 'big', text: big })
    tab2.collection('notes').watch({ kind: 'big' }, seen)
    tab2.collection('notes').watch(null, all)
    await tab1.collection('notes').update('n1', { $set: { kind: 'old' } })

    await vi.waitFor(() => expect(all).toHaveBeenCalledTimes(1))
    await new Promise((r) => setTimeout(r, 50))
    expect(seen).not.toHaveBeenCalled()
    await done()
  })
})

describe.each(stores)('insertion order on %s', (_name, make) => {
  const order = async (db: Ndb) => (await db.collection('c').search()).rows.map((r) => r._id)

  it('keeps the order across calls, after a call that failed, and on upsert', async () => {
    const db = new Ndb(dbName(), { store: make(), broadcast: false })
    const c = db.collection('c')

    await c.insert({ _id: 'a' })
    await expect(c.insert([{ _id: 'b' }, { _id: 'a' }])).rejects.toBeInstanceOf(NdbError)
    await c.insert([{ _id: 'c' }, { _id: 'd' }])
    await c.upsert({ _id: 'a', x: 1 })
    await c.update('e', { $set: { x: 1 } }, { upsert: true })
    await c.updateBy({ k: 'f' }, { $set: { x: 1 } }, { upsert: true })

    const ids = await order(db)

    expect(ids.slice(0, 4)).toEqual(['a', 'c', 'd', 'e'])
    expect(ids).toHaveLength(5)
    expect(await c.get('b')).toBeNull()
    await db.close()
  })
})

describe('react', () => {
  it('sends a big document with no body; a filtered watcher reads it from the store', async () => {
    const name = dbName()
    const tab1 = new Ndb(name, { store: idb() })
    const tab2 = new Ndb(name, { store: idb() })
    const all = vi.fn()
    const big = vi.fn()

    await tab2.collection('notes').count()
    tab2.collection('notes').watch(null, all)
    tab2.collection('notes').watch({ kind: 'big' }, big)

    await tab1.collection('notes').insert({ _id: 'n1', kind: 'big', text: 'x'.repeat(200_000) })
    await tab1.collection('notes').insert({ _id: 'n2', kind: 'small', text: 'hi' })

    await vi.waitFor(() => expect(all).toHaveBeenCalledTimes(2))
    await vi.waitFor(() => expect(big).toHaveBeenCalledTimes(1))

    expect(all.mock.calls[0]![0].doc).toBeUndefined()
    expect(all.mock.calls[1]![0].doc).toMatchObject({ _id: 'n2', text: 'hi' })
    expect(big.mock.calls[0]![0].doc.text).toHaveLength(200_000)

    await Promise.all([tab1.close(), tab2.close()])
  })
})

describe('react, first', () => {
  function List(props: { level: string }) {
    const { rows, loading } = useSearch<{ _id: string }>('logs', { query: { level: props.level } })

    return createElement('p', null, (loading ? 'loading' : 'ready') + ': ' + rows.map((r) => r._id).join(','))
  }

  it('keeps the old rows while a new body loads', async () => {
    const db = new Ndb(dbName(), { store: new MemoryStore(), broadcast: false })

    await db.collection('logs').insert([
      { _id: 'a', level: 'info' },
      { _id: 'b', level: 'error' },
    ])

    const view = render(createElement(NdbProvider, { db }, createElement(List, { level: 'info' })))

    expect(await screen.findByText('ready: a')).toBeTruthy()

    view.rerender(createElement(NdbProvider, { db }, createElement(List, { level: 'error' })))

    expect(screen.getByText('loading: a')).toBeTruthy()
    expect(await screen.findByText('ready: b')).toBeTruthy()
  })

  it('reads a document again only when it changes', async () => {
    const db = new Ndb(dbName(), { store: new MemoryStore(), broadcast: false })
    const c = db.collection('c')
    const get = vi.spyOn(c, 'get')

    await c.insert([{ _id: 'a', n: 1 }, { _id: 'b', n: 1 }])

    function One() {
      const { doc } = useDoc<{ n: number }>(c, 'a')

      return createElement('p', null, 'n=' + (doc?.n ?? '-'))
    }

    render(createElement(One))

    expect(await screen.findByText('n=1')).toBeTruthy()

    await act(async () => {
      await c.update('b', { $inc: { n: 1 } })
    })
    await act(async () => {
      await c.update('a', { $inc: { n: 1 } })
    })

    expect(await screen.findByText('n=2')).toBeTruthy()
    expect(get).toHaveBeenCalledTimes(2)
  })
})

describe('react, more', () => {
  function Rows(props: { coll: string; query: Record<string, unknown>; seen?: string[] }) {
    const { rows, loading, error } = useSearch<{ _id: string }>(props.coll, { query: props.query })
    const text = (loading ? 'loading' : 'ready') + ': ' + rows.map((r) => r._id).join(',') + (error ? ' error' : '')

    props.seen?.push(text)

    return createElement('p', null, text)
  }

  async function setup() {
    const db = new Ndb(dbName(), { store: new MemoryStore(), broadcast: false })

    await db.collection('logs').insert([{ _id: 'a', level: 'info' }])
    await db.collection('users').insert([{ _id: 'u1', level: 'info' }])

    return db
  }

  const app = (db: Ndb, props: Parameters<typeof Rows>[0]) => createElement(NdbProvider, { db }, createElement(Rows, props))

  it('does not show loading again when a write reads the rows again', async () => {
    const db = await setup()
    const seen: string[] = []

    render(app(db, { coll: 'logs', query: { level: 'info' }, seen }))
    expect(await screen.findByText('ready: a')).toBeTruthy()

    seen.length = 0

    await act(async () => {
      await db.collection('logs').insert({ _id: 'b', level: 'info' })
    })

    expect(await screen.findByText('ready: a,b')).toBeTruthy()
    expect(seen.filter((s) => s.startsWith('loading'))).toEqual([])
  })

  it('does not keep the rows of another collection', async () => {
    const db = await setup()
    const view = render(app(db, { coll: 'logs', query: { level: 'info' } }))

    expect(await screen.findByText('ready: a')).toBeTruthy()

    view.rerender(app(db, { coll: 'users', query: { level: 'info' } }))

    expect(screen.getByText('loading:')).toBeTruthy()
    expect(await screen.findByText('ready: u1')).toBeTruthy()
  })

  it('keeps the old rows with the error of a bad body', async () => {
    const db = await setup()
    const view = render(app(db, { coll: 'logs', query: { level: 'info' } }))

    expect(await screen.findByText('ready: a')).toBeTruthy()

    view.rerender(app(db, { coll: 'logs', query: { level: { $bad: 1 } } }))

    expect(await screen.findByText('ready: a error')).toBeTruthy()
  })

  it('gives null after the document is deleted, and keeps the old document while a new id loads', async () => {
    const db = await setup()
    const c = db.collection('logs')

    await c.insert({ _id: 'b', level: 'error' })

    function One(props: { id: string }) {
      const { doc, loading } = useDoc<{ level: string }>(c, props.id)

      return createElement('p', null, (loading ? 'loading ' : '') + (doc?.level ?? 'none'))
    }

    const view = render(createElement(One, { id: 'a' }))

    expect(await screen.findByText('info')).toBeTruthy()

    view.rerender(createElement(One, { id: 'b' }))

    expect(screen.getByText('loading info')).toBeTruthy()
    expect(await screen.findByText('error')).toBeTruthy()

    await act(async () => {
      await c.delete('b')
    })

    expect(await screen.findByText('none')).toBeTruthy()
  })
})

describe('sqlite', () => {
  it('reads and writes the insertion counter once per call', async () => {
    const log: string[] = []
    const db = new Ndb(dbName(), { store: nodeSqlite(log), broadcast: false })
    const c = db.collection('c')

    await c.count()
    log.length = 0
    await c.insert(Array.from({ length: 10 }, (_, i) => ({ n: i })))

    expect(log.filter((s) => s.includes('ndb_meta'))).toHaveLength(2)
    await db.close()
  })

  it('writes no counter when a call only changes documents', async () => {
    const log: string[] = []
    const db = new Ndb(dbName(), { store: nodeSqlite(log), broadcast: false })
    const c = db.collection('c', { indexes: ['g'] })

    await c.insert(Array.from({ length: 10 }, (_, i) => ({ g: 'x', n: i })))
    log.length = 0
    await c.updateBy({ g: 'x' }, { $inc: { n: 1 } }, { many: true })

    expect(log.filter((s) => s.includes('ndb_meta'))).toEqual([])
    await db.close()
  })

  it('uses the WAL journal', async () => {
    const name = dbName()
    const db = new Ndb(name, { store: nodeSqlite(), broadcast: false })

    await db.collection('c').insert({ a: 1 })

    const file = new DatabaseSync(sqliteFile(name))

    expect(file.prepare('PRAGMA journal_mode').get()).toEqual({ journal_mode: 'wal' })
    file.close()
    await db.close()
  })
})
