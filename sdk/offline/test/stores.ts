import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { IDBKeyRange, indexedDB } from 'fake-indexeddb'
import { IndexedDbStore } from '@/indexeddb'
import { MemoryStore } from '@/memory'
import { SqliteStore } from '@/sqlite'
import type { Store } from '@/store'

const dir = mkdtempSync(join(tmpdir(), 'ndb-offline-'))

/** sqliteFile is the file of the test database name. */
export function sqliteFile(name: string): string {
  return join(dir, name + '.db')
}

/** nodeSqlite is a SQLite store on node:sqlite, one file per database: the SqliteStore of the tests. log gets each statement. */
export function nodeSqlite(log?: string[]): Store {
  return new SqliteStore(async (name) => {
    const db = new DatabaseSync(sqliteFile(name))

    return {
      all: async (sql, params = []) => {
        log?.push(sql)

        return db.prepare(sql).all(...(params as never[])) as Record<string, unknown>[]
      },
      run: async (sql, params = []) => {
        log?.push(sql)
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
