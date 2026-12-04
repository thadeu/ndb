import { describe, expect, it } from 'vitest'
import { Ndb } from '@/ndb'
import { dbName, stores } from './stores.js'

const seed = Array.from({ length: 12 }, (_, i) => ({
  _id: 'c' + String(i).padStart(2, '0'),
  status: i % 3 === 0 ? 'missed' : 'answered',
  dur: i,
}))

for (const [name, make] of stores) {
  describe('query builder: ' + name, () => {
    async function open() {
      const db = new Ndb(dbName(), { store: make(), broadcast: false })
      const calls = db.collection('calls', { indexes: ['status'] })

      await calls.insert(seed)

      return { db, calls }
    }

    const ids = (rows: { _id?: unknown }[]) => rows.map((r) => r._id)

    it('is thenable, and all() gives the same rows', async () => {
      const { db, calls } = await open()
      const q = calls.query({ status: 'missed' }).sort({ _id: 1 })

      expect(ids(await q)).toEqual(['c00', 'c03', 'c06', 'c09'])
      expect(ids(await q.all())).toEqual(['c00', 'c03', 'c06', 'c09'])
      await db.close()
    })

    it('combines query, not, or, sort, skip, limit and fields', async () => {
      const { db, calls } = await open()

      const rows = await calls
        .query({ dur: { $gte: 2 } })
        .not({ status: 'missed' })
        .or({ dur: { $lt: 5 } }, { dur: { $gt: 9 } })
        .sort({ dur: -1 })
        .skip(1)
        .limit(3)
        .fields('_id', 'dur')

      expect(rows.map((r) => r.dur)).toEqual([10, 4, 2])
      expect(Object.keys(rows[0]!).sort()).toEqual(['_id', '_v', 'dur'])
      await db.close()
    })

    it('merges two clauses on the same field with $and', async () => {
      const { db, calls } = await open()

      expect((await calls.query({ dur: { $gt: 2 } }).query({ dur: { $lt: 5 } })).map((r) => r.dur).sort()).toEqual([3, 4])
      await db.close()
    })

    it('gives the first and the last row, or null', async () => {
      const { db, calls } = await open()

      expect((await calls.sort({ dur: -1 }).first())?.dur).toBe(11)
      expect((await calls.sort({ dur: -1 }).last())?.dur).toBe(0)
      expect((await calls.query({ status: 'missed' }).last())?._id).toBe('c09')
      expect((await calls.sort({ _id: 1 }).limit(3).last())?._id).toBe('c02')
      expect((await calls.sort({ _id: 1 }).page(2, 4).last())?._id).toBe('c07')
      expect((await calls.first())?._id).toBe('c00')
      expect((await calls.last())?._id).toBe('c11')
      expect(await calls.query({ status: 'zzz' }).first()).toBeNull()
      expect(await calls.query({ status: 'zzz' }).last()).toBeNull()
      await db.close()
    })

    it('counts with no limit, skip or sort', async () => {
      const { db, calls } = await open()

      expect(await calls.query({ status: 'missed' }).limit(1).skip(1).count()).toBe(4)
      expect(await calls.count({ status: 'answered' })).toBe(8)
      await db.close()
    })

    it('walks every row with each(), page by page (limit is the page size)', async () => {
      const { db, calls } = await open()
      const seen: unknown[] = []

      for await (const row of calls.query({ status: 'answered' }).sort({ _id: 1 }).limit(3).each()) {
        seen.push(row._id)
      }

      expect(seen).toEqual(['c01', 'c02', 'c04', 'c05', 'c07', 'c08', 'c10', 'c11'])

      const all: unknown[] = []

      for await (const row of calls.each()) {
        all.push(row._id)
      }

      expect(all).toHaveLength(12)
      await db.close()
    })

    it('pages with page(n, size), and with after() and nextCursor', async () => {
      const { db, calls } = await open()
      const q = calls.sort({ _id: 1 }).limit(5)

      expect(ids(await calls.sort({ _id: 1 }).page(3, 4))).toEqual(['c08', 'c09', 'c10', 'c11'])
      expect(ids(await q)).toEqual(['c00', 'c01', 'c02', 'c03', 'c04'])
      expect(ids(await q.after(q.nextCursor))).toEqual(['c05', 'c06', 'c07', 'c08', 'c09'])
      await db.close()
    })

    it('never changes a query: each step gives a new one', async () => {
      const { db, calls } = await open()
      const base = calls.query({ status: 'missed' })

      base.limit(1)
      base.sort({ _id: -1 })

      expect(await base.count()).toBe(4)
      expect(ids(await base.sort({ _id: 1 }))).toEqual(['c00', 'c03', 'c06', 'c09'])
      await db.close()
    })
  })
}
