/**
 * OpSqliteStore: the store of a React Native app with no Expo, on
 * @op-engineering/op-sqlite (also in an Expo dev build).
 *
 *   import { open } from '@op-engineering/op-sqlite'
 *   import { OpSqliteStore } from '@ndbcorp/offline/op-sqlite'
 *
 *   const db = new Ndb('my-app', { store: new OpSqliteStore({ open }) })
 *
 * The app passes open, so this package does not load native code.
 */

import { SqliteStore } from './sqlite.js'

interface OpDatabase {
  execute(sql: string, params?: unknown[]): Promise<{ rows?: unknown[] }>
  close(): void
}

export interface OpSqliteModule {
  open(opts: { name: string }): OpDatabase
}

export class OpSqliteStore extends SqliteStore {
  constructor(sqlite: OpSqliteModule) {
    super(async (name) => {
      const db = sqlite.open({ name: 'ndb-' + name + '.db' })

      return {
        all: async (sql, params = []) => ((await db.execute(sql, params)).rows ?? []) as Record<string, unknown>[],
        run: async (sql, params = []) => {
          await db.execute(sql, params)
        },
        close: async () => db.close(),
      }
    })
  }
}
