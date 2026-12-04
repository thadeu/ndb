/**
 * SqliteStore keeps the database in SQLite, through a small driver. Expo
 * (expo-sqlite) and React Native (op-sqlite) are drivers of a few lines,
 * in their own entry points. Three tables hold every collection, and
 * ndb_blobs the blobs.
 */

import { toBytes } from './blob.js'
import type { Rec, Store, StoreTx } from './store.js'

/** SqliteDriver is what a store needs from a SQLite library. */
export interface SqliteDriver {
  /** all runs a query and gives its rows as objects. */
  all(sql: string, params?: unknown[]): Promise<Record<string, unknown>[]>

  /** run runs a statement that gives no rows. */
  run(sql: string, params?: unknown[]): Promise<void>

  close(): Promise<void>
}

const SCHEMA = [
  'CREATE TABLE IF NOT EXISTS ndb_docs (c TEXT NOT NULL, id TEXT NOT NULL, seq INTEGER NOT NULL, v INTEGER NOT NULL, doc TEXT NOT NULL, PRIMARY KEY (c, id))',
  'CREATE TABLE IF NOT EXISTS ndb_ix (c TEXT NOT NULL, f TEXT NOT NULL, k TEXT NOT NULL, id TEXT NOT NULL, PRIMARY KEY (c, f, k, id))',
  'CREATE TABLE IF NOT EXISTS ndb_meta (k TEXT PRIMARY KEY, v TEXT)',
  'CREATE TABLE IF NOT EXISTS ndb_blobs (ref TEXT PRIMARY KEY, type TEXT NOT NULL, data BLOB)',
]

export class SqliteStore implements Store {
  private driver: SqliteDriver | null = null
  private queue: Promise<unknown> = Promise.resolve()

  /** connect opens the SQLite database of name; each driver entry point gives it. */
  constructor(private connect: (name: string) => Promise<SqliteDriver>) {}

  async open(name: string): Promise<void> {
    this.driver = await this.connect(name)

    // WAL: a write does not block the reads, and a commit writes less to the disk.
    await this.driver.all('PRAGMA journal_mode=WAL')

    for (const sql of SCHEMA) {
      await this.driver.run(sql)
    }
  }

  async close(): Promise<void> {
    await this.driver?.close()
    this.driver = null
  }

  async destroy(): Promise<void> {
    const d = this.need()

    await d.run('DELETE FROM ndb_docs')
    await d.run('DELETE FROM ndb_ix')
    await d.run('DELETE FROM ndb_meta')
    await d.run('DELETE FROM ndb_blobs')
    await this.close()
  }

  private need(): SqliteDriver {
    if (!this.driver) {
      throw new Error('ndb offline: the SQLite store is closed')
    }

    return this.driver
  }

  /** tx runs one transaction at a time, with BEGIN and COMMIT (ROLLBACK on a throw). */
  tx<T>(write: boolean, fn: (t: StoreTx) => Promise<T>): Promise<T> {
    const run = async () => {
      const d = this.need()

      await d.run(write ? 'BEGIN IMMEDIATE' : 'BEGIN')

      try {
        const out = await fn(this.view(d))

        await d.run('COMMIT')

        return out
      } catch (err) {
        await d.run('ROLLBACK')

        throw err
      }
    }

    const next = this.queue.then(run, run)

    this.queue = next.catch(() => undefined)

    return next
  }

  private view(d: SqliteDriver): StoreTx {
    const toRec = (r: Record<string, unknown>): Rec => ({ id: r.id as string, seq: Number(r.seq), v: Number(r.v), doc: JSON.parse(r.doc as string) })

    return {
      get: async (coll, id) => {
        const rows = await d.all('SELECT id, seq, v, doc FROM ndb_docs WHERE c = ? AND id = ?', [coll, id])

        return rows[0] ? toRec(rows[0]) : undefined
      },
      put: (coll, rec) => d.run('INSERT OR REPLACE INTO ndb_docs (c, id, seq, v, doc) VALUES (?, ?, ?, ?, ?)', [coll, rec.id, rec.seq, rec.v, JSON.stringify(rec.doc)]),
      delete: (coll, id) => d.run('DELETE FROM ndb_docs WHERE c = ? AND id = ?', [coll, id]),
      all: async (coll) => (await d.all('SELECT id, seq, v, doc FROM ndb_docs WHERE c = ?', [coll])).map(toRec),
      clear: (coll) => d.run('DELETE FROM ndb_docs WHERE c = ?', [coll]),
      ixAdd: (coll, field, key, id) => d.run('INSERT OR IGNORE INTO ndb_ix (c, f, k, id) VALUES (?, ?, ?, ?)', [coll, field, key, id]),
      ixRemove: (coll, field, key, id) => d.run('DELETE FROM ndb_ix WHERE c = ? AND f = ? AND k = ? AND id = ?', [coll, field, key, id]),
      ixRange: async (coll, field, lo, hi) => (await d.all('SELECT id FROM ndb_ix WHERE c = ? AND f = ? AND k >= ? AND k < ?', [coll, field, lo, hi])).map((r) => r.id as string),
      ixClear: (coll, field) => (field === undefined ? d.run('DELETE FROM ndb_ix WHERE c = ?', [coll]) : d.run('DELETE FROM ndb_ix WHERE c = ? AND f = ?', [coll, field])),
      getMeta: async (key) => {
        const rows = await d.all('SELECT v FROM ndb_meta WHERE k = ?', [key])

        return rows[0] ? JSON.parse(rows[0].v as string) : undefined
      },
      setMeta: (key, value) => d.run('INSERT OR REPLACE INTO ndb_meta (k, v) VALUES (?, ?)', [key, JSON.stringify(value ?? null)]),
      putBlob: (ref, type, data) => d.run('INSERT OR REPLACE INTO ndb_blobs (ref, type, data) VALUES (?, ?, ?)', [ref, type, data]),
      // An empty blob is kept as NULL by some drivers.
      getBlob: async (ref) => {
        const rows = await d.all('SELECT type, data FROM ndb_blobs WHERE ref = ?', [ref])

        return rows[0] ? { type: rows[0].type as string, data: toBytes(rows[0].data ?? new Uint8Array(0)) } : undefined
      },
      deleteBlob: async (ref) => {
        if (!(await d.all('SELECT 1 FROM ndb_blobs WHERE ref = ?', [ref])).length) {
          return false
        }

        await d.run('DELETE FROM ndb_blobs WHERE ref = ?', [ref])

        return true
      },
    }
  }
}
