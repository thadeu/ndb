import { describe, expect, it, vi } from 'vitest'
import { NdbError } from '@/errors'
import { Ndb } from '@/ndb'
import type { Store } from '@/store'
import { dbName, stores } from './stores.js'

async function code(p: Promise<unknown>): Promise<string> {
  const err = await p.then(
    () => null,
    (e: unknown) => e,
  )

  expect(err).toBeInstanceOf(NdbError)

  return (err as NdbError).code
}

describe.each(stores)('collection on %s', (_name, make) => {
  function open(opts: { now?: () => number; store?: Store; name?: string } = {}): Ndb {
    return new Ndb(opts.name ?? dbName(), { store: opts.store ?? make(), broadcast: false, now: opts.now })
  }

  it('inserts with a made _id, versions and insertion order', async () => {
    const db = open()
    const todos = db.collection('todos')

    const one = await todos.insert({ title: 'a' })
    const many = await todos.insert([{ _id: 't2', title: 'b' }, { _id: 't3', title: 'c', _v: 9 }])

    expect(one._id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
    expect(one._v).toBe(1)
    expect(many).toEqual([
      { _id: 't2', _v: 1 },
      { _id: 't3', _v: 1 },
    ])
    expect(await todos.get('t3')).toEqual({ _v: 1, _id: 't3', title: 'c' })
    expect((await todos.search()).rows.map((r) => r.title)).toEqual(['a', 'b', 'c'])
    expect(await todos.get('nope')).toBeNull()
    await db.close()
  })

  it('refuses bad documents, a used _id, and is all or nothing', async () => {
    const db = open()
    const todos = db.collection('todos')

    await todos.insert({ _id: 'a' })

    expect(await code(todos.insert({ _id: 'a' }))).toBe('duplicate_id')
    expect(await code(todos.insert({ _id: 5 } as never))).toBe('invalid_id')
    expect(await code(todos.insert({ x: { $gt: 1 } }))).toBe('invalid_field')
    expect(await code(todos.insert([{ _id: 'b' }, { _id: 'a' }]))).toBe('duplicate_id')
    expect(await todos.get('b')).toBeNull()
    expect(await todos.count()).toBe(1)
    await db.close()
  })

  it('upserts by merging top-level fields', async () => {
    const db = open()
    const users = db.collection('users')

    await users.insert({ _id: 'u1', name: 'Ana', plan: 'free' })

    expect(await users.upsert({ _id: 'u1', plan: 'pro' })).toEqual({ _id: 'u1', _v: 2 })
    expect(await users.upsertAll([{ _id: 'u2', name: 'Bia' }])).toEqual([{ _id: 'u2', _v: 1 }])
    expect(await users.get('u1')).toEqual({ _v: 2, _id: 'u1', name: 'Ana', plan: 'pro' })
    await db.close()
  })

  it('updates with operators, a guard and an upsert', async () => {
    const db = open()
    const stock = db.collection('stock')

    await stock.insert({ _id: 'sku', qty: 5, tags: ['a', 'b'] })

    const res = await stock.update('sku', { $inc: { qty: -1 }, $push: { tags: 'c' }, $set: { 'meta.seen': true } })

    expect(res).toEqual({ matched: 1, modified: 1, doc: { _v: 2, _id: 'sku', qty: 4, tags: ['a', 'b', 'c'], meta: { seen: true } } })
    expect(await stock.update('sku', { $set: { qty: 4 } })).toMatchObject({ matched: 1, modified: 0 })
    expect(await stock.update('sku', { $inc: { qty: 1 } }, { guard: { _v: 1 } })).toEqual({ matched: 0, modified: 0 })
    expect(await stock.update('sku', { $pull: { tags: 'a' }, $max: { qty: 10 } }, { guard: { _v: 2 } })).toMatchObject({ modified: 1, doc: { _v: 3, qty: 10, tags: ['b', 'c'] } })
    expect(await stock.update('nope', { $set: { a: 1 } })).toEqual({ matched: 0, modified: 0 })
    expect(await stock.update('new', { $set: { a: 1 }, $setOnInsert: { b: 2 } }, { upsert: true })).toMatchObject({ doc: { _v: 1, _id: 'new', a: 1, b: 2 } })
    expect(await code(stock.update('sku', { $set: { qty: 1 }, $inc: { qty: 1 } }))).toBe('conflicting_update')
    expect(await code(stock.update('sku', { $set: { _id: 'x' } }))).toBe('immutable_id')
    expect(await code(stock.update('sku', { qty: 1 }))).toBe('unknown_operator')
    expect(await code(stock.update('sku', { $inc: { tags: 1 } }))).toBe('invalid_field')
    await db.close()
  })

  it('updates and deletes by query, one or many', async () => {
    const db = open()
    const calls = db.collection('calls', { indexes: ['status'] })

    await calls.insert([
      { _id: 'c1', status: 'open', n: 1 },
      { _id: 'c2', status: 'open', n: 2 },
      { _id: 'c3', status: 'done', n: 3 },
    ])

    expect(await calls.updateBy({ status: 'open' }, { $inc: { n: 10 } })).toMatchObject({ matched: 1, modified: 1, doc: { _id: 'c1', n: 11 } })
    expect(await calls.updateBy({ status: 'open' }, { $set: { seen: true } }, { many: true })).toEqual({ matched: 2, modified: 2 })
    expect(await calls.updateBy({ status: 'new', queue: 'x' }, { $set: { n: 0 } }, { upsert: true })).toMatchObject({ doc: { status: 'new', queue: 'x', n: 0 } })
    expect(await code(calls.updateBy({}, { $set: { a: 1 } }))).toBe('empty_filter')
    expect(await code(calls.updateBy({ n: { $gt: 0 } }, { $set: { a: 1 } }, { many: true }))).toBe('unindexed_many')
    expect(await calls.deleteBy({ status: 'open' }, { many: true })).toEqual({ deleted: 2 })
    expect(await calls.delete('c3')).toEqual({ deleted: 1 })
    expect(await calls.delete('c3')).toEqual({ deleted: 0 })
    expect(await calls.count()).toBe(1)
    await db.close()
  })

  it('keeps unique keys', async () => {
    const db = open()
    const users = db.collection('users', { unique: ['email'] })

    await users.insert([
      { _id: 'u1', email: 'a@x' },
      { _id: 'u2', email: 'b@x' },
      { _id: 'u3' },
      { _id: 'u4' },
    ])

    expect(await code(users.insert({ email: 'a@x' }))).toBe('unique_violation')
    expect(await code(users.update('u2', { $set: { email: 'a@x' } }))).toBe('unique_violation')
    expect(await users.update('u1', { $set: { email: 'a@x', n: 1 } })).toMatchObject({ modified: 1 })

    await users.delete('u1')

    expect(await users.insert({ email: 'a@x' })).toMatchObject({ _v: 1 })
    await db.close()
  })

  it('pages with after, counts, and uses the indexes for equality and ranges', async () => {
    const db = open()
    const logs = db.collection('logs', { indexes: ['level', 'n', 'account,at'], time: 'at' })
    const docs = Array.from({ length: 25 }, (_, i) => ({ _id: 'l' + String(i).padStart(2, '0'), level: i % 3 === 0 ? 'error' : 'info', n: i, account: 'a' + (i % 2), at: new Date(Date.UTC(2026, 0, 1, i)).toISOString() }))

    await logs.insert(docs)

    const seen: string[] = []
    let after = ''

    do {
      const page = await logs.search({ query: { level: 'info' }, sort: { n: -1 }, limit: 4, after: after || undefined, count: true })

      expect(page.total).toBe(after ? page.total : 16)
      seen.push(...page.rows.map((r) => r._id as string))
      after = page.next
    } while (after)

    expect(seen).toEqual(docs.filter((d) => d.level === 'info').map((d) => d._id).reverse())
    expect(await logs.count({ n: { $gte: 10, $lt: 13 } })).toBe(3)
    expect(await logs.count({ account: 'a1', at: { $gte: '2026-01-01T10:00:00Z' } })).toBe(7)
    expect(await logs.count({ level: { $in: ['error', 'nope'] } })).toBe(9)
    await db.close()
  })

  it('aggregates', async () => {
    const db = open()
    const calls = db.collection('calls', { time: 'ts' })

    await calls.insert([
      { queue: 'sales', dur: 10, ts: '2026-01-01T10:15:00Z' },
      { queue: 'sales', dur: 30, ts: '2026-01-01T10:45:00Z' },
      { queue: 'support', dur: 5, ts: '2026-01-01T11:00:00Z' },
    ])

    const res = await calls.aggregate([{ $group: { _id: '$queue', n: { $count: {} }, avg: { $avg: '$dur' } } }, { $sort: { n: -1 } }])

    expect(res.rows).toEqual([
      { _id: 'sales', n: 2, avg: 20 },
      { _id: 'support', n: 1, avg: 5 },
    ])

    const hours = await calls.aggregate([{ $group: { _id: { $dateTrunc: { date: '$ts', unit: 'hour' } }, n: { $count: {} } } }], { limit: 1 })

    expect(hours.rows).toEqual([{ _id: '2026-01-01T10:00:00Z', n: 2 }])
    expect(hours.next).not.toBe('')
    expect((await calls.aggregate([{ $group: { _id: { $dateTrunc: { date: '$ts', unit: 'hour' } }, n: { $count: {} } } }], { after: hours.next })).rows).toEqual([{ _id: '2026-01-01T11:00:00Z', n: 1 }])

    const items = db.collection('orders')

    await items.insert([{ items: [{ sku: 'a', q: 1 }, { sku: 'b', q: 2 }] }, { items: [{ sku: 'a', q: 3 }] }])

    expect((await items.aggregate([{ $unwind: '$items' }, { $group: { _id: '$items.sku', q: { $sum: '$items.q' } } }])).rows).toEqual([
      { _id: 'a', q: 4 },
      { _id: 'b', q: 2 },
    ])
    await db.close()
  })

  it('hides and sweeps expired documents (ttl, expiresField, expireIn)', async () => {
    let now = Date.UTC(2026, 0, 10)
    const db = open({ now: () => now })
    const sessions = db.collection('sessions', { time: 'at', ttl: '1d' })
    const tokens = db.collection('tokens', { expiresField: 'exp' })

    await sessions.insert([
      { _id: 'old', at: '2026-01-08T00:00:00Z' },
      { _id: 'new', at: '2026-01-09T12:00:00Z' },
    ])
    await tokens.insert({ _id: 't1' }, { expireIn: '1h' })

    expect((await sessions.search()).rows.map((r) => r._id)).toEqual(['new'])
    expect(await sessions.get('old')).toBeNull()
    expect(await tokens.get('t1')).toMatchObject({ exp: '2026-01-10T01:00:00Z' })

    now += 2 * 3_600_000

    expect(await tokens.get('t1')).toBeNull()
    expect(await tokens.sweep()).toBe(1)

    await sessions.sweep()

    expect(await db.tx(false, (t) => t.get('sessions', 'old'))).toBeUndefined()
    expect(await db.tx(false, (t) => t.get('sessions', 'new'))).toBeDefined()
    expect(await code(sessions.insert({}, { expireIn: '1h' }))).toBe('ttl_not_enabled')
    await db.close()
  })

  it('tells watchers about the changes that match', async () => {
    const db = open()
    const todos = db.collection('todos')
    const all = vi.fn()
    const done = vi.fn()

    const stopAll = todos.watch(null, all)

    todos.watch({ done: true }, done)

    await todos.insert({ _id: 't1', done: false })
    await todos.update('t1', { $set: { done: true } })
    await todos.delete('t1')
    stopAll()
    await todos.truncate()

    expect(all.mock.calls.map(([c]) => c.op)).toEqual(['insert', 'update', 'delete'])
    expect(done.mock.calls.map(([c]) => [c.op, c._v])).toEqual([
      ['update', 2],
      ['delete', 2],
      ['truncate', undefined],
    ])
    await db.close()
  })

  it('builds an index added later, and drops one that left the definition', async () => {
    const db = open()
    let c = db.collection('c')

    await c.insert([
      { _id: '1', g: 'x' },
      { _id: '2', g: 'y' },
    ])

    c = db.collection('c', { indexes: ['g'] })

    expect((await c.search({ query: { g: 'y' } })).rows).toEqual([{ _id: '2', g: 'y' }])

    c = db.collection('c', { indexes: [] })

    expect((await c.search({ query: { g: 'y' } })).rows).toEqual([{ _id: '2', g: 'y' }])
    await db.close()
  })

  it('destroys the database: a new open finds nothing', async () => {
    const name = dbName()
    const db = open({ name })

    await db.collection('c').insert({ _id: '1' })
    await db.destroy()

    const again = open({ name })

    expect(await again.collection('c').count()).toBe(0)
    await again.close()
  })

  it('keeps the data when the database opens again', async () => {
    if (_name === 'memory') {
      return
    }

    const name = dbName()
    const db = open({ name })

    await db.collection('c', { indexes: ['g'] }).insert({ _id: '1', g: 'x' })
    await db.close()

    const again = open({ name })

    expect(await again.collection('c', { indexes: ['g'] }).search({ query: { g: 'x' } })).toMatchObject({ rows: [{ _id: '1' }] })
    expect(await again.collection('c').insert({ _id: '2' })).toEqual({ _id: '2', _v: 1 })
    expect((await again.collection('c').search()).rows.map((r) => r._id)).toEqual(['1', '2'])
    await again.close()
  })
})
