/**
 * ExpoSqliteStore: the store of an Expo app, on expo-sqlite (also in Expo Go).
 *
 *   import * as SQLite from 'expo-sqlite'
 *   import { ExpoSqliteStore } from '@ndbcorp/offline/expo-sqlite'
 *
 *   const db = new Ndb('my-app', { store: new ExpoSqliteStore(SQLite) })
 *
 * The app passes the module, so this package does not load native code.
 */

import { SqliteStore } from './sqlite.js'

interface ExpoDatabase {
  getAllAsync(sql: string, params: unknown[]): Promise<unknown[]>
  runAsync(sql: string, params: unknown[]): Promise<unknown>
  closeAsync(): Promise<void>
}

export interface ExpoSqliteModule {
  openDatabaseAsync(name: string): Promise<ExpoDatabase>
}

export class ExpoSqliteStore extends SqliteStore {
  constructor(sqlite: ExpoSqliteModule) {
    super(async (name) => {
      const db = await sqlite.openDatabaseAsync('ndb-' + name + '.db')

      return {
        all: async (sql, params = []) => (await db.getAllAsync(sql, params)) as Record<string, unknown>[],
        run: async (sql, params = []) => {
          await db.runAsync(sql, params)
        },
        close: () => db.closeAsync(),
      }
    })
  }
}
