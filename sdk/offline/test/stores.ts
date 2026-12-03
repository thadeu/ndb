import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { IDBKeyRange, indexedDB } from 'fake-indexeddb'
import { IndexedDbStore } from '../src/indexeddb.js'
import { MemoryStore } from '../src/memory.js'
import { SqliteStore } from '../src/sqlite.js'
import type { Store } from '../src/store.js'

const dir = mkdtempSync(join(tmpdir(), 'ndb-offline-'))

/** nodeSqlite is a SQLite store on node:sqlite, one file per database: the SqliteStore of the tests. */
export function nodeSqlite(): Store {
  return new SqliteStore(async (name) => {
    const db = new DatabaseSync(join(dir, name + '.db'))

    return {
      all: async (sql, params = []) => db.prepare(sql).all(...(params as never[])) as Record<string, unknown>[],
      run: async (sql, params = []) => {
        db.prepare(sql).run(...(params as never[]))
      },
      close: async () => db.close(),
    }
  })
}

export const stores: [string, () => Store][] = [
  ['memory', () => new MemoryStore()],
  ['indexeddb', () => new IndexedDbStore({ indexedDB, IDBKeyRange })],
  ['sqlite', nodeSqlite],
]

let n = 0

/** dbName is a new database name, so tests never share data. */
export function dbName(): string {
  n++

  return 'test-' + process.pid + '-' + n
}
