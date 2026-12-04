/**
 * The contract of a store: where the documents and the index keys live.
 * A store knows nothing of queries; the engine of the package plans and
 * matches. Every store passes the same suite (test/store.contract.ts).
 *
 * Three tables, whatever the collection:
 *
 *   docs  (coll, id) -> Rec        the documents
 *   ix    (coll, field, key, id)    the index keys (a string order)
 *   meta  key -> value             counters and the state of indexes
 *   blobs ref -> type, bytes        the blobs (ref is sha256:<hex>)
 */

import type { Doc } from './value.js'

export interface Rec {
  id: string

  // seq is the insertion position (no sort is insertion order).
  seq: number

  // v is the version of the document.
  v: number

  doc: Doc
}

export interface StoreTx {
  get(coll: string, id: string): Promise<Rec | undefined>
  put(coll: string, rec: Rec): Promise<void>
  delete(coll: string, id: string): Promise<void>

  /** all gives the documents of a collection, in any order. */
  all(coll: string): Promise<Rec[]>
  clear(coll: string): Promise<void>

  ixAdd(coll: string, field: string, key: string, id: string): Promise<void>
  ixRemove(coll: string, field: string, key: string, id: string): Promise<void>

  /** ixRange gives the ids with lo <= key < hi, in any order. */
  ixRange(coll: string, field: string, lo: string, hi: string): Promise<string[]>

  /** ixClear removes the keys of one index, or of every index of coll. */
  ixClear(coll: string, field?: string): Promise<void>

  getMeta(key: string): Promise<unknown>
  setMeta(key: string, value: unknown): Promise<void>

  /** putBlob keeps the bytes of ref (it puts them again when ref is there). */
  putBlob(ref: string, type: string, data: Uint8Array): Promise<void>
  getBlob(ref: string): Promise<{ type: string; data: Uint8Array } | undefined>

  /** deleteBlob is true when there was a blob. */
  deleteBlob(ref: string): Promise<boolean>
}

export interface Store {
  /** open prepares the store of the database name. It is called once, before the first tx. */
  open(name: string): Promise<void>

  /**
   * tx runs fn in one transaction: all of its writes, or none when fn
   * throws. A read tx (write false) makes no change. fn must await only
   * the calls of t, so an IndexedDB transaction stays open.
   */
  tx<T>(write: boolean, fn: (t: StoreTx) => Promise<T>): Promise<T>

  close(): Promise<void>

  /** destroy removes the whole database. */
  destroy(): Promise<void>
}
