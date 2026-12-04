# Offline (on the device)

The package `@ndbcorp/offline` is ndb on the device: the same query language, in the browser (IndexedDB) and on the phone (SQLite). There is no daemon and no network. The data stays on the device.

Use it in place of Dexie or of an IndexedDB wrapper, for the data of a web app or of a React Native app: drafts, history, a cache, the state of a form, a list that must work with no network.

The source is in [`sdk/offline`](https://github.com/thadeu/ndb/tree/main/sdk/offline).

- The queries, the sort, the cursors, the write operators and the aggregate pipeline are the ones of the daemon. The package runs the shared cases of `spec/cases`, so a query gives the same rows here and on a server.
- The sync with a daemon (or with Ndb Cloud) is not in this version. It is the next step.

## Install

```sh
pnpm add @ndbcorp/offline
```

It has no dependencies. React, `expo-sqlite` and `@op-engineering/op-sqlite` are optional peers: install only the one you use.

| Import | What |
|---|---|
| `@ndbcorp/offline` | `Ndb` (the default export), `Collection`, `NdbError`, `SqliteStore` |
| `@ndbcorp/offline/indexeddb` | `IndexedDbStore`: the browser (the default store) |
| `@ndbcorp/offline/memory` | `MemoryStore`: tests, and a page with no storage |
| `@ndbcorp/offline/expo-sqlite` | `ExpoSqliteStore`: Expo, also in Expo Go |
| `@ndbcorp/offline/op-sqlite` | `OpSqliteStore`: React Native with no Expo |
| `@ndbcorp/offline/react` | `NdbProvider`, `useSearch`, `useDoc`, `useAggregate`, `useNdb` |

## Open a database

```ts
import Ndb from '@ndbcorp/offline'

const db = new Ndb('my-app')

const todos = db.collection('todos', {
  time: 'at',
  indexes: ['done', 'list_id,at'],
  unique: ['slug'],
})
```

- `new Ndb(name)` does not open anything. The first call opens the store, so you can import the module on a server (Next.js) with no error.
- With no `store`, the browser store is used (IndexedDB). On a platform with no IndexedDB, the first call throws `NdbError` with the code `no_store`.
- One name is one database. Two tabs of the same site with the same name share the data.

The options of `new Ndb(name, opts)`:

| Option | Default | What |
|---|---|---|
| `store` | `IndexedDbStore` | where the data lives |
| `now` | `Date.now` | the clock in ms: date math, `ttl`, `expireIn` (tests) |
| `id` | UUIDv7 | the maker of a new `_id` |
| `sweepEvery` | `60000` | how often, in ms, expired documents are deleted |
| `broadcast` | `true` | send the changes to the other tabs (`BroadcastChannel`) |

The definition of `db.collection(name, def)` has the keys of the daemon:

| Key | What |
|---|---|
| `time` | the time field: its RFC 3339 strings compare as times; `ttl` and `retention` use it |
| `ttl` | a document expires this long after its time field (`"30d"`, `"12h"`, `"2w"`) |
| `retention` | documents older than this, by the time field, are not returned |
| `expiresField` | a field with the instant a document expires (RFC 3339 or unix seconds) |
| `indexes` | fields with an index: `"status"`, or a compound `"list_id,at"` |
| `unique` | fields whose value two documents cannot share |

- The values of the time field are RFC 3339 strings (`new Date().toISOString()`). `ttl`, `retention` and `expiresField` also take unix seconds; not milliseconds.
- An index is built the first time the collection is used with it. An index that leaves the definition is removed.
- From the instant a document expires, reads do not return it. It is deleted when the collection opens and then every `sweepEvery` ms.
- `db.collection(name)` with no definition gives the collection as it was defined before.

## Write

```ts
const { _id, _v } = await todos.insert({ title: 'Buy milk', done: false, at: new Date().toISOString() })

await todos.insert([{ title: 'a' }, { title: 'b' }])
await todos.upsert({ _id: 'settings', theme: 'dark' })

await todos.update(_id, { $set: { done: true }, $inc: { edits: 1 } })
await todos.update(_id, { $push: { tags: 'home' } }, { guard: { _v: 2 } })
await todos.update('draft', { $set: { text: 'hi' } }, { upsert: true })

await todos.updateBy({ list_id: 'l1', done: false }, { $set: { done: true } }, { many: true })

await todos.delete(_id)
await todos.deleteBy({ done: true }, { many: true })
```

- A write is in the store when the promise resolves. A call with many documents writes all of them or none.
- `_id` is a string. Without one, a UUIDv7 is made (time ordered).
- `_v` is the version: 1 at insert, plus one at each write that changes the document. `guard: { _v: n }` writes only when the document is still at version `n` (`matched: 0` when it is not).
- `upsert` merges the top-level fields into the stored document. `update` with `{ upsert: true }` creates the document with `$set` and `$setOnInsert`. `updateBy` with `{ upsert: true }` creates it from the plain fields of the query.
- `many: true` needs `_id` or a field with an index in the query (`unindexed_many`), as on the daemon.
- `expireIn: '1h'` (with `expiresField` in the definition) sets the expiry of the document.
- The write operators are `$set`, `$setOnInsert`, `$unset`, `$inc`, `$push` (with `$each`), `$pull`, `$min` and `$max`. See [query.md](../query.md).

The answers:

| Call | Answer |
|---|---|
| `insert(doc)`, `upsert(doc)` | `{ _id, _v }` |
| `insert(docs)`, `upsertAll(docs)` | `[{ _id, _v }, ...]` |
| `update`, `updateBy` | `{ matched, modified, doc? }` (`doc` is the document after the write; not with `many`) |
| `delete`, `deleteBy` | `{ deleted }` |

## Read

```ts
const doc = await todos.get('t1')

const { rows, next, total } = await todos.search({
  query: { done: false, at: { $gte: 'now-7d/d' }, title: { $regex: 'milk', $options: 'i' } },
  sort: { at: -1 },
  fields: ['title', 'at'],
  limit: 20,
  count: true,
})

const more = await todos.search({ query: { done: false }, sort: { at: -1 }, limit: 20, after: next })

const open = await todos.count({ done: false })
```

A query can also be built step by step, with the names of the [TypeScript client](typescript.md#query) (`@thadeu/ndb`). Each step gives a new query; `await` (or `all()`) runs it.

```ts
const open = await todos.query({ done: false }).sort({ at: -1 }).limit(20)
const newest = await todos.query({ done: false }).sort({ at: -1 }).first() // or null
const oldest = await todos.query({ done: false }).sort({ at: -1 }).last()  // or null
const n = await todos.query({ done: false }).count()

for await (const todo of todos.query({ done: false }).limit(500).each()) {
  // every row, 500 per page
}

const q = todos.sort({ at: -1 }).limit(20)
const page1 = await q
const page2 = await q.after(q.nextCursor)
```

- Steps: `query` (ANDed), `not`, `or`, `sort`, `limit`, `skip`, `page(n, size)`, `after`, `fields`. Then `all`, `first`, `last`, `count` or `each`. The collection has the same names as shortcuts: `todos.first()`, `todos.last()`, `todos.all()`, `todos.each()`.
- `last()` is the end of the order of the first row: the sort is turned around and one row is read. With no sort, the order is `_id` (a UUIDv7 `_id` is time ordered). With a limit, a skip or a cursor, it is the last row of that window (the window is read whole).
- The rows have `_v`, as with the TypeScript client.

The body of `search` is the body of `POST /{c}/_search`: `query`, `sort`, `fields`, `limit`, `skip`, `after`, `count`, `versions`, `per`. See [the queries page](../http/queries.md).

- `limit` 0 (or no `limit`) gives every row.
- `next` is the cursor of the next page; it is `""` on the last page.
- `get` gives the document with `_v`, or `null`.
- Date math (`now-7d/d`) works on the time field.

## Aggregate

```ts
const { rows } = await todos.aggregate([
  { $match: { at: { $gte: 'now-30d/d' } } },
  { $group: { _id: { $dateTrunc: { date: '$at', unit: 'day' } }, n: { $count: {} } } },
  { $sort: { _id: 1 } },
])
```

The stages and accumulators are the ones of [aggregate.md](../aggregate.md), with no `$lookup`.

## Watch

```ts
const stop = todos.watch({ done: true }, (change) => {
  console.log(change.op, change._id, change.doc)
})

stop()
```

- `change.op` is `insert`, `update`, `delete` or `truncate`. `doc` is the document after the write (before it, for a delete).
- The filter is matched on `doc`. A `null` filter gets every change.
- The changes of the other tabs of the same database come too (`BroadcastChannel`). A document bigger than 64 KB (as JSON) goes to the other tabs with no `doc`: there, a watcher with a filter reads it from the store before it matches, and a watcher with no filter gets the change with no `doc`. A delete of such a document goes to every watcher, with no `doc`.
- When another tab deletes the database (`destroy`), this tab closes its connection, so the delete is not blocked. The next call opens the database again.
- There are no consumer positions, no `ack` and no replay: a closed tab does not get the changes it missed. Read again with `search` when the page opens.

## React and Next.js

```tsx
'use client'

import Ndb from '@ndbcorp/offline'
import { NdbProvider, useSearch } from '@ndbcorp/offline/react'

const db = new Ndb('my-app')

db.collection('todos', { time: 'at', indexes: ['done'] })

export function App() {
  return (
    <NdbProvider db={db}>
      <OpenTodos />
    </NdbProvider>
  )
}

function OpenTodos() {
  const { rows, loading } = useSearch('todos', { query: { done: false }, sort: { at: -1 } })

  if (loading) {
    return <p>Loading…</p>
  }

  return rows.map((todo) => <p key={todo._id}>{todo.title}</p>)
}
```

| Hook | Gives |
|---|---|
| `useSearch(coll, body)` | `{ rows, total, next, loading, error }` |
| `useAggregate(coll, pipeline, opts?)` | `{ rows, total, next, loading, error }` |
| `useDoc(coll, id)` | `{ doc, loading, error }` |
| `useNdb()` | the `Ndb` of the provider |

- `coll` is a name (it needs `NdbProvider`) or a `Collection`.
- A hook reads again after each write to its collection, in this tab or in another one. Many writes in one tick give one read. `useDoc` reads again only after a write to its document.
- While a new body (or a new id) loads, the hook keeps the rows of the old one, with `loading: true`, so a list does not go empty at each key press. A read after a write does not set `loading`. With another collection, the hook starts with no rows.
- A new body object with the same content does not read again.
- On the server, the hooks give `loading: true` and do not read, so the first render on the client matches the HTML of the server.
- Writes are plain calls: `await todos.update(id, { $set: { done: true } })`. The hooks see them.

## Expo

```ts
import Ndb from '@ndbcorp/offline'
import { ExpoSqliteStore } from '@ndbcorp/offline/expo-sqlite'
import * as SQLite from 'expo-sqlite'

const db = new Ndb('my-app', { store: new ExpoSqliteStore(SQLite) })
```

`npx expo install expo-sqlite` first. The SQLite stores use the WAL journal: a write does not block the reads. You give the module to the store, so the package loads no native code of its own. The hooks are the same as on the web. The file of the database is `ndb-<name>.db`. A full app is in [`examples/offline-expo`](https://github.com/thadeu/ndb/tree/main/examples/offline-expo).

## React Native with no Expo

```ts
import Ndb from '@ndbcorp/offline'
import { OpSqliteStore } from '@ndbcorp/offline/op-sqlite'
import { open } from '@op-engineering/op-sqlite'

const db = new Ndb('my-app', { store: new OpSqliteStore({ open }) })
```

## Blobs

A photo, a short video, a CSV or a PDF goes in the blob store, not in a document. A document is JSON, and JSON can not keep bytes: a `Blob`, an `ArrayBuffer` or a typed array in a document is refused with `invalid_doc`. `putBlob` keeps the bytes and gives the reference of the daemon; the document keeps only the reference.

```ts
const ref = await db.putBlob(file) // a File from <input type="file">
// { $blob: 'sha256:9f86d0...', size: 18234567, type: 'video/mp4' }

await videos.insert({ name: file.name, file: ref })

const bytes = await db.getBlob(ref) // Uint8Array
const url = URL.createObjectURL(new Blob([bytes], { type: ref.type }))

await db.deleteBlob(ref) // true when there was a blob
```

- `putBlob(data, type?)` takes a `Uint8Array`, an `ArrayBuffer`, a `Blob` or `File`, or a string (UTF-8). `type` defaults to the type of the `Blob`, else `application/octet-stream`.
- `getBlob` and `deleteBlob` take the reference, `'sha256:<hex>'` or the bare hex. A blob that is not there: `getBlob` throws `not_found`. A bad reference: `invalid_blob_ref`.
- The reference is the SHA-256 of the bytes, as on the daemon (`putBlob` and `getBlob` of the [TypeScript client](typescript.md) have the same names). The same bytes are one blob: `deleteBlob` removes it for every document that has the reference. Only the offline package has `deleteBlob`; space on a device is small.
- Where the bytes live: an object store `blobs` in IndexedDB (the database of 1.32.0 is upgraded on the first open; a tab that still runs 1.32.0 must reload), a table `ndb_blobs` in SQLite, a `Map` in `MemoryStore`.
- Size: a browser gives a site a part of the free disk, and can delete the data of a site that is not used. Call `navigator.storage.persist()` to ask it to keep the data. On a phone, a blob is read whole into memory: keep each one to some tens of MB.

## Other stores

A store keeps the documents and the index keys. It knows nothing of queries: the package plans and matches. To use another SQLite library, give `SqliteStore` a driver with `all`, `run` and `close`:

```ts
import { SqliteStore } from '@ndbcorp/offline'

const store = new SqliteStore(async (name) => {
  const conn = openMySqlite(name + '.db')

  return {
    all: async (sql, params) => conn.query(sql, params),
    run: async (sql, params) => { await conn.exec(sql, params) },
    close: async () => conn.close(),
  }
})
```

A store of your own implements `Store` (`open`, `tx`, `close`, `destroy`), and its transaction has the blob calls (`putBlob`, `getBlob`, `deleteBlob`). The contract is in `sdk/offline/src/store.ts`, and the suite every store passes is `sdk/offline/test/store.contract.ts`.

## Errors

A refused call throws `NdbError`. Its `code` is the code of the daemon: `invalid_query`, `invalid_pipeline`, `invalid_field`, `unknown_operator`, `no_update`, `conflicting_update`, `immutable_id`, `empty_filter`, `unindexed_many`, `duplicate_id`, `unique_violation`, `invalid_id`, `invalid_doc`, `cursor_invalid`, `cursor_mismatch`, `ttl_not_enabled`, `not_found`, `invalid_blob_ref`. Two codes are only here: `no_store` (no IndexedDB, and no store given) and `invalid_duration`.

```ts
import { NdbError } from '@ndbcorp/offline'

try {
  await users.insert({ email: 'a@x.com' })
} catch (err) {
  if (err instanceof NdbError && err.code === 'unique_violation') {
    showError('This email is used')
  }
}
```

## Not in this version

- The sync with a daemon or with Ndb Cloud.
- `$lookup`, collection patterns (`logs-*`), databases, encrypted and blind fields, streams, watch with `ack`.
- A range read of a blob (`Range` on the daemon): `getBlob` gives all the bytes.
- `explain` and `snapshot` are accepted and do nothing.

## Size and speed

- A query with `_id`, or an equality (`$eq`, `$in`) on the first field of an index, reads only the matching documents. A range (`$gt`, `$lte`) on a number or a time field with an index reads only its part of the index. Other queries read the whole collection.
- Plan for thousands to some hundreds of thousands of documents per collection, as with Dexie. For more, keep the data on a daemon.

See also: [Move from Dexie](offline-dexie.md).
