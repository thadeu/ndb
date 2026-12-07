import { afterAll, describe, expect, it } from 'vitest'
import { ioredis } from '@/ioredis'
import { collName, unixDb } from './helpers.js'

const db = unixDb()

afterAll(() => db.close())

// The daemon answers 100 rows to a search with no limit. A range or a
// revRange with no count gives every entry, as XRANGE with no COUNT.
describe('stream range with no count', () => {
  it('gives every entry', async () => {
    const s = db.stream<{ order: number }>(collName())

    await s.appendMany(Array.from({ length: 1250 }, (_, i) => ({ order: i })))

    const all = await s.range()

    expect(all).toHaveLength(1250)
    expect([all[0]!.doc.order, all[1249]!.doc.order]).toEqual([0, 1249])

    const rev = await s.revRange()

    expect(rev).toHaveLength(1250)
    expect(rev[0]!.doc.order).toBe(1249)
    expect(await s.range('-', '+', 5)).toHaveLength(5)
  })

  it('gives every entry to xrange with no count in the Redis commands', async () => {
    const name = collName()
    const s = db.stream<{ order: number }>(name)

    await s.appendMany(Array.from({ length: 1250 }, (_, i) => ({ order: i })))

    expect(await ioredis(db).xrange(name, '-', '+')).toHaveLength(1250)
  })
})
