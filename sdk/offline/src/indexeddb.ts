/**
 * IndexedDbStore keeps the database in IndexedDB, the storage of the
 * browser: no small size limit (localStorage has about 5 MB), and
 * transactions. Four object stores (docs, ix, meta, blobs) hold every
 * collection, so a new collection or index needs no version upgrade.
 * Version 2 added blobs.
 */

import { toBytes } from './blob.js'
import type { Rec, Store, StoreTx } from './store.js'

export interface IndexedDbDeps {
  indexedDB: IDBFactory
  IDBKeyRange: typeof IDBKeyRange
}

const STORES = ['docs', 'ix', 'meta', 'blobs']
const VERSION = 2

function done<T>(req: IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error)
  })
}

export class IndexedDbStore implements Store {
  private db: IDBDatabase | null = null
  private name = ''
  private closed = false
  private deps: IndexedDbDeps | null
  private queue: Promise<unknown> = Promise.resolve()

  /** deps are for tests (fake-indexeddb) and for a platform with the API elsewhere. */
  constructor(deps?: IndexedDbDeps) {
    this.deps = deps ?? null
  }

  private api(): IndexedDbDeps {
    return this.deps ?? { indexedDB: globalThis.indexedDB, IDBKeyRange: globalThis.IDBKeyRange }
  }

  async open(name: string): Promise<void> {
    this.name = name

    const req = this.api().indexedDB.open('ndb:' + name, VERSION)

    req.onupgradeneeded = (ev) => {
      const db = req.result

      if (ev.oldVersion < 1) {
        db.createObjectStore('docs', { keyPath: ['c', 'id'] })
        db.createObjectStore('ix', { keyPath: ['c', 'f', 'k', 'id'] })
        db.createObjectStore('meta', { keyPath: 'k' })
      }

      if (ev.oldVersion < 2) {
        db.createObjectStore('blobs', { keyPath: 'ref' })
      }
    }

    this.db = await done(req)
    this.closed = false

    // Another tab deletes the database or opens a new version: close, so it is not blocked.
    // The next call opens the database again.
    this.db.onversionchange = () => {
      this.db?.close()
      this.db = null
    }
  }

  async close(): Promise<void> {
    this.closed = true
    this.db?.close()
    this.db = null
  }

  async destroy(): Promise<void> {
    await this.close()
    await done(this.api().indexedDB.deleteDatabase('ndb:' + this.name) as unknown as IDBRequest<unknown>)
  }

  /** tx runs one transaction at a time, so the code of two transactions never mixes. */
  tx<T>(write: boolean, fn: (t: StoreTx) => Promise<T>): Promise<T> {
    const run = () => this.run(write, fn)
    const next = this.queue.then(run, run)

    this.queue = next.catch(() => undefined)

    return next
  }

  private async run<T>(write: boolean, fn: (t: StoreTx) => Promise<T>): Promise<T> {
    if (!this.db && !this.closed && this.name) {
      await this.open(this.name)
    }

    if (!this.db) {
      throw new Error('ndb offline: the IndexedDB store is closed')
    }

    const tx = this.db.transaction(STORES, write ? 'readwrite' : 'readonly')
    const finished = new Promise<void>((resolve, reject) => {
      tx.oncomplete = () => resolve()
      tx.onerror = () => reject(tx.error)
      tx.onabort = () => reject(tx.error ?? new Error('ndb offline: the transaction was aborted'))
    })

    finished.catch(() => undefined)

    let out: T

    try {
      out = await fn(this.view(tx))
    } catch (err) {
      try {
        tx.abort()
      } catch {
        // The transaction ended already.
      }

      throw err
    }

    await finished

    return out
  }

  private view(tx: IDBTransaction): StoreTx {
    const K = this.api().IDBKeyRange
    const docs = tx.objectStore('docs')
    const ix = tx.objectStore('ix')
    const meta = tx.objectStore('meta')
    const blobs = tx.objectStore('blobs')
    const toRec = (row: { id: string; seq: number; v: number; doc: Rec['doc'] } | undefined): Rec | undefined => row && { id: row.id, seq: row.seq, v: row.v, doc: row.doc }

    return {
      get: async (coll, id) => toRec(await done(docs.get([coll, id]))),
      put: async (coll, rec) => {
        await done(docs.put({ c: coll, id: rec.id, seq: rec.seq, v: rec.v, doc: rec.doc }))
      },
      delete: async (coll, id) => {
        await done(docs.delete([coll, id]))
      },
      all: async (coll) => (await done(docs.getAll(K.bound([coll], [coll, []])))).map((r) => toRec(r)!),
      clear: async (coll) => {
        await done(docs.delete(K.bound([coll], [coll, []])))
      },
      ixAdd: async (coll, field, key, id) => {
        await done(ix.put({ c: coll, f: field, k: key, id }))
      },
      ixRemove: async (coll, field, key, id) => {
        await done(ix.delete([coll, field, key, id]))
      },
      ixRange: async (coll, field, lo, hi) => {
        const rows = await done(ix.getAll(K.bound([coll, field, lo], [coll, field, hi], false, true)))

        return rows.map((r: { id: string }) => r.id)
      },
      ixClear: async (coll, field) => {
        const range = field === undefined ? K.bound([coll], [coll, []]) : K.bound([coll, field], [coll, field, []])

        await done(ix.delete(range))
      },
      getMeta: async (key) => (await done(meta.get(key)))?.v,
      setMeta: async (key, value) => {
        await done(meta.put({ k: key, v: value }))
      },
      putBlob: async (ref, type, data) => {
        await done(blobs.put({ ref, type, data }))
      },
      getBlob: async (ref) => {
        const row = await done(blobs.get(ref))

        return row && { type: row.type, data: toBytes(row.data) }
      },
      deleteBlob: async (ref) => {
        if (!(await done(blobs.count(ref)))) {
          return false
        }

        await done(blobs.delete(ref))

        return true
      },
    }
  }
}
