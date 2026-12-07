import { afterAll, describe, expect, it } from 'vitest'
import { collName, unixDb } from './helpers.js'

const db = unixDb()

afterAll(() => db.close())

// A search with count: N counts up to N: over it, total is N and
// totalRelation is 'gte'. count: true is exact ('eq').
describe('a count up to a number', () => {
  it('gives the relation of the total', async () => {
    const items = db.collection(collName(), { fields: { n: { type: 'number' } } })

    await items.insert(Array.from({ length: 20 }, (_, i) => ({ _id: `i${String(i).padStart(2, '0')}`, n: i })))

    const capped = await items.search({ limit: 1, count: 5 })

    expect([capped.total, capped.totalRelation]).toEqual([5, 'gte'])

    const exact = await items.search({ limit: 1, count: true })

    expect([exact.total, exact.totalRelation]).toEqual([20, 'eq'])
  })
})
