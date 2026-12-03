/**
 * The contract of a store. A new store is done when it passes this suite.
 */

import { describe, expect, it } from 'vitest'
import type { Rec, Store } from '../src/store.js'
import { dbName } from './stores.js'

const rec = (id: string, seq: number, doc: Record<string, unknown> = {}): Rec => ({ id, seq, v: 1, doc: { _id: id, ...doc } })

export function storeContract(name: string, make: () => Store): void {
  describe('store contract: ' + name, () => {
    async function opened(): Promise<Store> {
      const s = make()

      await s.open(dbName())

      return s
    }

    it('puts, gets, lists and deletes documents per collection', async () => {
      const s = await opened()

      await s.tx(true, async (t) => {
        await t.put('a', rec('1', 1, { x: 1 }))
        await t.put('a', rec('2', 2))
        await t.put('b', rec('1', 1, { y: 2 }))
      })

      await s.tx(false, async (t) => {
        expect(await t.get('a', '1')).toEqual(rec('1', 1, { x: 1 }))
        expect(await t.get('a', 'zz')).toBeUndefined()
        expect((await t.all('a')).map((r) => r.id).sort()).toEqual(['1', '2'])
        expect((await t.all('b')).map((r) => r.doc)).toEqual([{ _id: '1', y: 2 }])
      })

      await s.tx(true, (t) => t.delete('a', '1'))

      expect(await s.tx(false, (t) => t.all('a'))).toEqual([rec('2', 2)])
      await s.close()
    })

    it('keeps a copy: a change to a read document does not change the store', async () => {
      const s = await opened()

      await s.tx(true, (t) => t.put('a', rec('1', 1, { x: 1 })))

      const got = await s.tx(false, (t) => t.get('a', '1'))

      got!.doc.x = 99

      expect((await s.tx(false, (t) => t.get('a', '1')))!.doc.x).toBe(1)
      await s.close()
    })

    it('answers index ranges with lo <= key < hi', async () => {
      const s = await opened()

      await s.tx(true, async (t) => {
        await t.ixAdd('a', 'f', 'k1', '1')
        await t.ixAdd('a', 'f', 'k2', '2')
        await t.ixAdd('a', 'f', 'k2', '3')
        await t.ixAdd('a', 'g', 'k2', '9')
        await t.ixAdd('b', 'f', 'k2', '8')
      })

      await s.tx(false, async (t) => {
        expect((await t.ixRange('a', 'f', 'k2', 'k2\x00')).sort()).toEqual(['2', '3'])
        expect((await t.ixRange('a', 'f', 'k', 'l')).sort()).toEqual(['1', '2', '3'])
        expect(await t.ixRange('a', 'f', 'k1', 'k2')).toEqual(['1'])
      })

      await s.tx(true, async (t) => {
        await t.ixRemove('a', 'f', 'k2', '2')
        await t.ixClear('a', 'g')
      })

      await s.tx(false, async (t) => {
        expect(await t.ixRange('a', 'f', 'k2', 'k2\x00')).toEqual(['3'])
        expect(await t.ixRange('a', 'g', 'k', 'l')).toEqual([])
        expect(await t.ixRange('b', 'f', 'k', 'l')).toEqual(['8'])
      })

      await s.tx(true, (t) => t.ixClear('a'))

      expect(await s.tx(false, (t) => t.ixRange('a', 'f', 'k', 'l'))).toEqual([])
      await s.close()
    })

    it('keeps meta values', async () => {
      const s = await opened()

      await s.tx(true, (t) => t.setMeta('seq:a', 5))
      await s.tx(true, (t) => t.setMeta('ix:a', { fields: ['f'] }))

      await s.tx(false, async (t) => {
        expect(await t.getMeta('seq:a')).toBe(5)
        expect(await t.getMeta('ix:a')).toEqual({ fields: ['f'] })
        expect(await t.getMeta('nope')).toBeUndefined()
      })

      await s.close()
    })

    it('undoes every write of a transaction that throws', async () => {
      const s = await opened()

      await s.tx(true, (t) => t.put('a', rec('1', 1, { x: 1 })))

      await expect(
        s.tx(true, async (t) => {
          await t.put('a', rec('1', 1, { x: 2 }))
          await t.put('a', rec('2', 2))
          await t.ixAdd('a', 'f', 'k', '2')
          await t.setMeta('seq:a', 2)
          await t.clear('b')

          throw new Error('boom')
        }),
      ).rejects.toThrow('boom')

      await s.tx(false, async (t) => {
        expect(await t.all('a')).toEqual([rec('1', 1, { x: 1 })])
        expect(await t.ixRange('a', 'f', 'k', 'l')).toEqual([])
        expect(await t.getMeta('seq:a')).toBeUndefined()
      })

      await s.close()
    })

    it('runs transactions one after the other', async () => {
      const s = await opened()
      const order: string[] = []

      await Promise.all(
        ['x', 'y', 'z'].map((id) =>
          s.tx(true, async (t) => {
            order.push('start ' + id)
            await t.put('a', rec(id, 1))
            order.push('end ' + id)
          }),
        ),
      )

      expect(order).toEqual(['start x', 'end x', 'start y', 'end y', 'start z', 'end z'])
      await s.close()
    })

    it('clears a collection and destroys the database', async () => {
      const s = await opened()

      await s.tx(true, async (t) => {
        await t.put('a', rec('1', 1))
        await t.put('b', rec('1', 1))
      })
      await s.tx(true, (t) => t.clear('a'))

      expect(await s.tx(false, (t) => t.all('a'))).toEqual([])
      expect(await s.tx(false, (t) => t.all('b'))).toHaveLength(1)

      await s.destroy()
    })
  })
}
