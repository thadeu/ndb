/**
 * @ndbcorp/offline: the ndb query language on the device. See
 * docs/dev/clients/offline.md.
 */

import { Ndb } from './ndb.js'

export default Ndb

export { Ndb, type NdbOptions } from './ndb.js'
export type { BlobData, BlobRef } from './blob.js'
export {
  Collection,
  type AggregateOptions,
  type Change,
  type CollectionDef,
  type DeleteResult,
  type InsertOptions,
  type ManyOptions,
  type SearchBody,
  type SearchResult,
  type UpdateOptions,
  type UpdateResult,
  type WriteResult,
} from './collection.js'
export { NdbError } from './errors.js'
export { Query } from './builder.js'
export type { Rec, Store, StoreTx } from './store.js'
export { SqliteStore, type SqliteDriver } from './sqlite.js'
export type { Doc } from './value.js'
