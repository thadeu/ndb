/**
 * MemoryStore keeps everything in Maps: for tests, for server rendering,
 * and when the device has no storage. Nothing is kept after a reload.
 */

import type { Rec, Store, StoreTx } from './store.js'

interface Bytes {
  type: string
  data: Uint8Array
}

type Undo = () => void

export class MemoryStore implements Store {
  private docs = new Map<string, Map<string, Rec>>()
  private ix = new Map<string, Map<string, Set<string>>>()
  private meta = new Map<string, unknown>()
  private blobs = new Map<string, Bytes>()
  private queue: Promise<unknown> = Promise.resolve()

  async open(): Promise<void> {}

  async close(): Promise<void> {}

  async destroy(): Promise<void> {
    this.docs.clear()
    this.ix.clear()
    this.meta.clear()
    this.blobs.clear()
  }

  /** tx runs one transaction at a time; a throw undoes its writes. */
  tx<T>(write: boolean, fn: (t: StoreTx) => Promise<T>): Promise<T> {
    const run = async () => {
      const undo: Undo[] = []

      try {
        return await fn(this.view(write ? undo : null))
      } catch (err) {
        for (const u of undo.reverse()) {
          u()
        }

        throw err
      }
    }

    const next = this.queue.then(run, run)

    this.queue = next.catch(() => undefined)

    return next
  }

  private coll(name: string): Map<string, Rec> {
    let m = this.docs.get(name)

    if (!m) {
      m = new Map()
      this.docs.set(name, m)
    }

    return m
  }

  private index(coll: string, field: string): Map<string, Set<string>> {
    const name = coll + '\x00' + field
    let m = this.ix.get(name)

    if (!m) {
      m = new Map()
      this.ix.set(name, m)
    }

    return m
  }

  private view(undo: Undo[] | null): StoreTx {
    const writable = () => {
      if (!undo) {
        throw new Error('ndb offline: a write in a read transaction')
      }

      return undo
    }

    return {
      get: async (coll, id) => clone(this.coll(coll).get(id)),
      put: async (coll, rec) => {
        const m = this.coll(coll)
        const old = m.get(rec.id)

        writable().push(() => (old ? m.set(rec.id, old) : m.delete(rec.id)))
        m.set(rec.id, clone(rec)!)
      },
      delete: async (coll, id) => {
        const m = this.coll(coll)
        const old = m.get(id)

        if (old) {
          writable().push(() => m.set(id, old))
          m.delete(id)
        }
      },
      all: async (coll) => [...this.coll(coll).values()].map((r) => clone(r)!),
      clear: async (coll) => {
        const old = this.docs.get(coll)

        writable().push(() => (old ? this.docs.set(coll, old) : this.docs.delete(coll)))
        this.docs.delete(coll)
      },
      ixAdd: async (coll, field, key, id) => {
        const m = this.index(coll, field)
        let ids = m.get(key)

        if (!ids) {
          ids = new Set()
          m.set(key, ids)
        }

        if (!ids.has(id)) {
          const set = ids

          writable().push(() => set.delete(id))
          set.add(id)
        }
      },
      ixRemove: async (coll, field, key, id) => {
        const ids = this.index(coll, field).get(key)

        if (ids?.has(id)) {
          writable().push(() => ids.add(id))
          ids.delete(id)
        }
      },
      ixRange: async (coll, field, lo, hi) => {
        const out: string[] = []

        for (const [key, ids] of this.index(coll, field)) {
          if (key >= lo && key < hi) {
            out.push(...ids)
          }
        }

        return out
      },
      ixClear: async (coll, field) => {
        const prefix = coll + '\x00'

        for (const [name, m] of [...this.ix]) {
          if (field === undefined ? name.startsWith(prefix) : name === prefix + field) {
            writable().push(() => this.ix.set(name, m))
            this.ix.delete(name)
          }
        }
      },
      getMeta: async (key) => clone(this.meta.get(key)),
      setMeta: async (key, value) => {
        const had = this.meta.has(key)
        const old = this.meta.get(key)

        writable().push(() => (had ? this.meta.set(key, old) : this.meta.delete(key)))
        this.meta.set(key, clone(value))
      },
      putBlob: async (ref, type, data) => {
        const old = this.blobs.get(ref)

        writable().push(() => (old ? this.blobs.set(ref, old) : this.blobs.delete(ref)))
        this.blobs.set(ref, { type, data: data.slice() })
      },
      getBlob: async (ref) => {
        const b = this.blobs.get(ref)

        return b && { type: b.type, data: b.data.slice() }
      },
      deleteBlob: async (ref) => {
        const old = this.blobs.get(ref)

        if (!old) {
          return false
        }

        writable().push(() => this.blobs.set(ref, old))
        this.blobs.delete(ref)

        return true
      },
    }
  }
}

function clone<T>(v: T): T {
  return v === undefined ? v : (JSON.parse(JSON.stringify(v)) as T)
}
