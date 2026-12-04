import { describe, expect, it } from 'vitest'
import { MemoryStore } from '@/memory'
import { Ndb } from '@/ndb'

const files = () => new Ndb('binary', { store: new MemoryStore(), broadcast: false }).collection('files')

const binaries: [string, unknown][] = [
  ['a Blob', new Blob([new Uint8Array(4)], { type: 'image/jpeg' })],
  ['an ArrayBuffer', new ArrayBuffer(4)],
  ['a Uint8Array', new Uint8Array([1, 2, 3])],
  ['a DataView', new DataView(new ArrayBuffer(4))],
]

describe('a binary value in a document', () => {
  for (const [what, value] of binaries) {
    it('refuses ' + what + ' on insert, and keeps nothing', async () => {
      const c = files()

      await expect(c.insert({ _id: 'a', meta: { file: value } })).rejects.toMatchObject({ code: 'invalid_doc' })
      expect(await c.get('a')).toBeNull()
    })
  }

  it('names the field and points to the blob store', async () => {
    await expect(files().insert({ _id: 'a', photos: [{ file: new Uint8Array(1) }] })).rejects.toThrow(/photos\.file.*db\.blob\.put/)
  })

  it('refuses a binary value in an update', async () => {
    const c = files()

    await c.insert({ _id: 'a', n: 1 })

    await expect(c.update('a', { $set: { file: new Uint8Array(1) } })).rejects.toMatchObject({ code: 'invalid_doc' })
    await expect(c.update('a', { $push: { files: { $each: [new ArrayBuffer(1)] } } })).rejects.toMatchObject({ code: 'invalid_doc' })
    expect(await c.get('a')).toMatchObject({ n: 1 })
  })

  it('keeps a blob reference', async () => {
    const c = files()
    const ref = { $blob: 'sha256:' + '0'.repeat(64), size: 4, type: 'image/jpeg' }

    await c.insert({ _id: 'a', file: ref })
    expect((await c.get('a'))?.file).toEqual(ref)
  })
})
