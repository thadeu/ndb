import { afterAll, describe, expect, it } from 'vitest'
import { collName, unixDb } from './helpers.js'

const db = unixDb()

afterAll(() => db.close())

// The daemon answers 100 rows to a search with no limit. all() with no
// limit follows the cursor to the last row; with a limit it is one page.
describe('all with no limit', () => {
  it('reads every page', async () => {
    const items = db.collection(collName(), { fields: { n: { type: 'number' } } })
    const docs = Array.from({ length: 1250 }, (_, i) => ({ _id: `i${String(i).padStart(4, '0')}`, n: i }))

    await items.insert(docs)

    expect((await items.query({}).all()).length).toBe(1250)
    expect((await items.query({}).limit(10).all()).length).toBe(10)
  })
})
