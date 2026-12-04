import { IDBKeyRange, indexedDB } from 'fake-indexeddb'
import { describe, expect, it } from 'vitest'
import { IndexedDbStore } from '@/indexeddb'
import { Ndb } from '@/ndb'
import { sha256 } from '@/sha256'
import { dbName, stores } from './stores.js'

const ABC = 'sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad'
const EMPTY = 'sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'

const text = (s: string) => new TextEncoder().encode(s)

const hex = (b: ArrayBuffer) => [...new Uint8Array(b)].map((x) => x.toString(16).padStart(2, '0')).join('')

describe('sha256 (the code for a platform with no crypto.subtle)', () => {
  it('gives the digest of the test vectors', () => {
    expect('sha256:' + sha256(text('abc'))).toBe(ABC)
    expect('sha256:' + sha256(new Uint8Array(0))).toBe(EMPTY)
  })

  it('gives the same digest as crypto.subtle, on every size around a block', async () => {
    for (const size of [1, 55, 56, 63, 64, 65, 119, 120, 1000, 100_003]) {
      const bytes = new Uint8Array(size).map((_, i) => (i * 31 + size) & 255)

      expect(sha256(bytes)).toBe(hex(await crypto.subtle.digest('SHA-256', bytes)))
    }
  })
})

describe('indexeddb made by 1.32.0 (version 1, no blobs)', () => {
  it('adds the blobs and keeps the documents', async () => {
    const name = dbName()
    const req = indexedDB.open('ndb:' + name, 1)

    req.onupgradeneeded = () => {
      req.result.createObjectStore('docs', { keyPath: ['c', 'id'] })
      req.result.createObjectStore('ix', { keyPath: ['c', 'f', 'k', 'id'] })
      req.result.createObjectStore('meta', { keyPath: 'k' })
    }

    const old = await new Promise<IDBDatabase>((resolve) => (req.onsuccess = () => resolve(req.result)))
    const tx = old.transaction('docs', 'readwrite')

    tx.objectStore('docs').put({ c: 'notes', id: 'a', seq: 1, v: 1, doc: { _id: 'a', text: 'kept' } })
    await new Promise((resolve) => (tx.oncomplete = resolve))
    old.close()

    const db = new Ndb(name, { store: new IndexedDbStore({ indexedDB, IDBKeyRange }), broadcast: false })

    expect(await db.collection('notes').get('a')).toMatchObject({ text: 'kept' })
    expect(await db.getBlob(await db.putBlob('abc'))).toEqual(text('abc'))
    await db.close()
  })
})

for (const [name, make] of stores) {
  describe('blobs: ' + name, () => {
    const open = (db = dbName()) => new Ndb(db, { store: make(), broadcast: false })

    it('puts bytes and gives the reference of the daemon', async () => {
      const db = open()

      expect(await db.putBlob(text('abc'), 'text/plain')).toEqual({ $blob: ABC, size: 3, type: 'text/plain' })
      expect(await db.putBlob(new Uint8Array(0))).toEqual({ $blob: EMPTY, size: 0, type: 'application/octet-stream' })
      await db.close()
    })

    it('takes a Blob (with its type), an ArrayBuffer and a string', async () => {
      const db = open()

      expect(await db.putBlob(new Blob(['abc'], { type: 'text/csv' }))).toEqual({ $blob: ABC, size: 3, type: 'text/csv' })
      expect((await db.putBlob(text('abc').buffer as ArrayBuffer)).$blob).toBe(ABC)
      expect(await db.putBlob('abc', 'text/plain')).toEqual({ $blob: ABC, size: 3, type: 'text/plain' })
      await db.close()
    })

    it('gives the bytes back by the reference, the ref string or the bare hex', async () => {
      const db = open()
      const photo = new Uint8Array(300_000).map((_, i) => i & 255)
      const ref = await db.putBlob(photo, 'image/jpeg')

      expect(await db.getBlob(ref)).toEqual(photo)
      expect(await db.getBlob(ref.$blob)).toEqual(photo)
      expect(await db.getBlob(ref.$blob.slice(7))).toEqual(photo)
      await db.close()
    })

    it.skipIf(name === 'memory')('keeps the blob after the database opens again', async () => {
      const name = dbName()
      const first = open(name)
      const ref = await first.putBlob('a pdf', 'application/pdf')

      await first.close()

      const again = open(name)

      expect(new TextDecoder().decode(await again.getBlob(ref))).toBe('a pdf')
      await again.close()
    })

    it('deletes a blob, and tells if there was one', async () => {
      const db = open()
      const ref = await db.putBlob('abc')

      expect(await db.deleteBlob(ref)).toBe(true)
      expect(await db.deleteBlob(ref)).toBe(false)
      await expect(db.getBlob(ref)).rejects.toMatchObject({ code: 'not_found' })
      await db.close()
    })

    it('refuses a reference that is not sha256:<64 hex>', async () => {
      const db = open()

      for (const bad of ['', 'abc', 'sha256:XYZ', 'sha256:' + 'A'.repeat(64), 'md5:' + 'a'.repeat(64)]) {
        await expect(db.getBlob(bad)).rejects.toMatchObject({ code: 'invalid_blob_ref' })
        await expect(db.deleteBlob(bad)).rejects.toMatchObject({ code: 'invalid_blob_ref' })
      }

      await db.close()
    })

    it('keeps the reference in a document', async () => {
      const db = open()
      const files = db.collection('files')
      const ref = await db.putBlob('name,total\na,1\n', 'text/csv')

      await files.insert({ _id: 'report', file: ref })

      const doc = await files.get('report')

      expect(doc?.file).toEqual(ref)
      expect(new TextDecoder().decode(await db.getBlob(doc!.file as typeof ref))).toBe('name,total\na,1\n')
      await db.close()
    })
  })
}
