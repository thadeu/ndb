/**
 * Ndb is one local database: a store and its collections. With no store
 * given, it uses IndexedDB (a browser); React Native passes a SQLite store.
 *
 *   const db = new Ndb('my-app')
 *   const todos = db.collection('todos', { indexes: ['done'] })
 */

import { type BlobData, type BlobRef, digest, read, refOf } from './blob.js'
import { type Change, Collection, type CollectionDef } from './collection.js'
import { NdbError } from './errors.js'
import { IndexedDbStore } from './indexeddb.js'
import type { Store, StoreTx } from './store.js'
import { newID } from './util.js'

export interface NdbOptions {
  // Where the data lives. Default: IndexedDbStore when the platform has IndexedDB.
  store?: Store

  // The clock, in ms (tests, date math, TTL). Default: Date.now.
  now?: () => number

  // The maker of a new _id. Default: a UUIDv7.
  id?: () => string

  // How often expired documents are deleted, in ms. Default: 60 s.
  sweepEvery?: number

  // Send changes to the other tabs of this browser (BroadcastChannel). Default: true.
  broadcast?: boolean
}

type Listener = (c: Change) => void

/** A change of a document bigger than this (JSON characters) goes to the other tabs with no doc. */
const BROADCAST_DOC_MAX = 64 * 1024

interface Channel {
  postMessage(msg: unknown): void
  close(): void
  onmessage: ((ev: { data: unknown }) => void) | null
}

export class Ndb {
  readonly name: string
  private opts: NdbOptions
  private opened: Promise<Store> | null = null
  private colls = new Map<string, Collection>()
  private listeners = new Map<string, Set<Listener>>()
  private channel: Channel | null = null
  private timer: ReturnType<typeof setInterval> | null = null
  private sweeping = new Set<Collection>()

  constructor(name: string, opts: NdbOptions = {}) {
    if (!name) {
      throw new TypeError('ndb offline: the database needs a name')
    }

    this.name = name
    this.opts = opts
  }

  /** collection gives the collection name; def sets or changes its definition. */
  collection(name: string, def?: CollectionDef): Collection {
    let c = this.colls.get(name)

    if (!c) {
      c = new Collection(this, name, def)
      this.colls.set(name, c)
    } else if (def) {
      c.define(def)
    }

    return c
  }

  now(): number {
    return this.opts.now ? this.opts.now() : Date.now()
  }

  newID(): string {
    return this.opts.id ? this.opts.id() : newID()
  }

  /** store opens the store once, at the first call that needs it. */
  store(): Promise<Store> {
    this.opened ??= (async () => {
      const store = this.opts.store ?? defaultStore()

      await store.open(this.name)
      this.listenOthers()

      return store
    })()

    return this.opened
  }

  async tx<T>(write: boolean, fn: (t: StoreTx) => Promise<T>): Promise<T> {
    return (await this.store()).tx(write, fn)
  }

  /** write runs fn in a write transaction, then tells the watchers what changed. */
  async write<T>(fn: (t: StoreTx, changes: Change[]) => Promise<T>): Promise<T> {
    const changes: Change[] = []
    const out = await this.tx(true, (t) => fn(t, changes))

    this.emit(changes)
    this.broadcast(changes)

    return out
  }

  listen(coll: string, fn: Listener): () => void {
    let set = this.listeners.get(coll)

    if (!set) {
      set = new Set()
      this.listeners.set(coll, set)
    }

    set.add(fn)

    return () => {
      set.delete(fn)
    }
  }

  private emit(changes: Change[]): void {
    for (const c of changes) {
      for (const fn of [...(this.listeners.get(c.coll) ?? [])]) {
        try {
          fn(c)
        } catch (err) {
          console.error('ndb offline: a watch callback failed', err)
        }
      }
    }
  }

  /** broadcast sends the changes to the other tabs; a big document stays out, they read it from the store. */
  private broadcast(changes: Change[]): void {
    if (!this.channel || changes.length === 0) {
      return
    }

    const slim = changes.map((c) => {
      if (!c.doc || JSON.stringify(c.doc).length <= BROADCAST_DOC_MAX) {
        return c
      }

      const out = { ...c }

      delete out.doc

      return out
    })

    this.channel.postMessage(slim)
  }

  private listenOthers(): void {
    const BC = (globalThis as { BroadcastChannel?: new (name: string) => Channel }).BroadcastChannel

    if (this.opts.broadcast === false || typeof BC !== 'function') {
      return
    }

    this.channel = new BC('ndb:' + this.name)
    this.channel.onmessage = (ev) => {
      if (Array.isArray(ev.data)) {
        this.emit(ev.data as Change[])
      }
    }
  }

  /** sweepLater deletes the expired documents of coll now and on a timer. */
  sweepLater(coll: Collection): void {
    this.sweeping.add(coll)
    void coll.sweep().catch(() => undefined)

    if (this.timer) {
      return
    }

    this.timer = setInterval(() => {
      for (const c of this.sweeping) {
        void c.sweep().catch(() => undefined)
      }
    }, this.opts.sweepEvery ?? 60_000)

    const t = this.timer as { unref?: () => void }

    t.unref?.()
  }

  /**
   * putBlob keeps bytes apart from the documents and gives the reference to
   * put in a document field: { $blob: 'sha256:<hex>', size, type }. type
   * defaults to the type of a Blob or File, else application/octet-stream.
   */
  async putBlob(data: BlobData, type?: string): Promise<BlobRef> {
    const got = await read(data, type)
    const ref = 'sha256:' + (await digest(got.bytes))

    await this.tx(true, (t) => t.putBlob(ref, got.type, got.bytes))

    return { $blob: ref, size: got.bytes.length, type: got.type }
  }

  /** getBlob gives the bytes of a blob; not_found when there is none. */
  async getBlob(ref: BlobRef | string): Promise<Uint8Array> {
    const key = refOf(ref)
    const got = await this.tx(false, (t) => t.getBlob(key))

    if (!got) {
      throw new NdbError('not_found', 'no blob ' + key)
    }

    return got.data
  }

  /**
   * deleteBlob removes a blob; true when there was one. The same bytes are
   * one blob: every document with this reference loses it.
   */
  async deleteBlob(ref: BlobRef | string): Promise<boolean> {
    const key = refOf(ref)

    return this.tx(true, (t) => t.deleteBlob(key))
  }

  async close(): Promise<void> {
    this.stop()

    if (this.opened) {
      await (await this.opened).close()
    }

    this.opened = null
  }

  /** destroy removes the whole database from the device. The store closes itself. */
  async destroy(): Promise<void> {
    const store = await this.store()

    this.stop()
    await store.destroy()
    this.opened = null
  }

  /** stop ends the sweep timer and the channel to the other tabs. */
  private stop(): void {
    if (this.timer) {
      clearInterval(this.timer)
      this.timer = null
    }

    this.channel?.close()
    this.channel = null
  }
}

function defaultStore(): Store {
  if (typeof (globalThis as { indexedDB?: unknown }).indexedDB === 'undefined') {
    throw new NdbError('no_store', 'this platform has no IndexedDB: give a store, such as new ExpoSqliteStore(SQLite)')
  }

  return new IndexedDbStore()
}
