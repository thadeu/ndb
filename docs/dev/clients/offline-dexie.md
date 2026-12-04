# Move from Dexie

This page shows the Dexie code of a web app, and the same code with `@ndbcorp/offline`. See [Offline](offline.md) for the full guide.

## Open

```ts
// Dexie
import Dexie from 'dexie'

const db = new Dexie('my-app')

db.version(2).stores({
  history: '++id, server, path, at',
  kv: 'key',
})
```

```ts
// ndb
import Ndb from '@ndbcorp/offline'

const db = new Ndb('my-app')

const history = db.collection('history', { time: 'at', indexes: ['server', 'path'], ttl: '90d' })
const kv = db.collection('kv')
```

- There is no `version()` and no upgrade function. A new collection or index needs no change of version: change the definition.
- The primary key is always `_id` (a string). Use your own key as `_id` (`kv` above), or let ndb make a UUIDv7.
- `ttl` deletes old history by itself. With Dexie it was a job of your own.

## Write

| Dexie | ndb |
|---|---|
| `db.history.add(row)` | `history.insert(row)` |
| `db.history.bulkAdd(rows)` | `history.insert(rows)` |
| `db.kv.put({ key, value })` | `kv.upsert({ _id: key, value })` |
| `db.history.update(id, { pinned: true })` | `history.update(id, { $set: { pinned: true } })` |
| `db.history.where({ server }).modify({ seen: true })` | `history.updateBy({ server }, { $set: { seen: true } }, { many: true })` |
| `db.history.delete(id)` | `history.delete(id)` |
| `db.history.where('at').below(cutoff).delete()` | `history.deleteBy({ at: { $lt: cutoff } }, { many: true })` (the field needs an index), or `ttl` |
| `db.history.clear()` | `history.truncate()` |
| `db.transaction('rw', ...)` | one call with many documents is one transaction |

## Read

| Dexie | ndb |
|---|---|
| `db.kv.get(key)` | `kv.get(key)` |
| `db.history.where({ server }).toArray()` | `await history.query({ server })` (or `.all()`) |
| `.first()` / `.last()` | `.first()` / `.last()` |
| `.each((r) => ...)` | `for await (const r of history.query({ server }).each())` |
| `db.history.where('server').anyOf(a, b)` | `query: { server: { $in: [a, b] } }` |
| `db.history.where('at').between(a, b)` | `query: { at: { $gte: a, $lt: b } }` |
| `.filter((r) => r.path.includes('logs'))` | `query: { path: { $regex: 'logs' } }` |
| `.reverse().sortBy('at')` | `.sort({ at: -1 })` |
| `.offset(20).limit(10)` | `.skip(20).limit(10)`, or `.after(q.nextCursor)` for the next page |
| `.count()` | `.count()`, or `history.count(query)` |
| (by hand) | `history.aggregate([{ $group: { _id: '$server', n: { $count: {} } } }])` |

In Dexie a query can use one index, and other conditions go in a JavaScript `filter`. In ndb a query is one object: the package picks the index, and matches the rest.

## Live queries in React

```tsx
// Dexie
import { useLiveQuery } from 'dexie-react-hooks'

const rows = useLiveQuery(() => db.history.where({ server }).reverse().sortBy('at'), [server])
```

```tsx
// ndb
import { useSearch } from '@ndbcorp/offline/react'

const { rows, loading } = useSearch(history, { query: { server }, sort: { at: -1 } })
```

- `useLiveQuery` gives `undefined` while it loads. `useSearch` gives `rows: []` and `loading: true`.
- There is no list of dependencies: the hook reads again when the body changes.
- A write in another tab updates the hook too.

## Files (Blob)

Dexie keeps a `Blob` in a field. Here a document is JSON: keep the bytes with `putBlob` and put the reference in the document. See [Blobs](offline.md#blobs).

```ts
// Dexie
await db.photos.add({ name: file.name, file })

// @ndbcorp/offline
await photos.insert({ name: file.name, file: await db.putBlob(file) })

const bytes = await db.getBlob(photo.file)
```

## Copy the old data

Read the Dexie tables once, write them to ndb, and then delete the Dexie database:

```ts
import Dexie from 'dexie'

async function moveFromDexie() {
  if (!(await Dexie.exists('my-app'))) {
    return
  }

  const old = new Dexie('my-app')

  old.version(2).stores({ history: '++id, server, path, at', kv: 'key' })

  const rows = await old.table('history').toArray()

  if (rows.length > 0) {
    await history.upsertAll(rows.map(({ id, at, ...row }) => ({ ...row, _id: String(id), at: new Date(at).toISOString() })))
  }

  const pairs = await old.table('kv').toArray()

  if (pairs.length > 0) {
    await kv.upsertAll(pairs.map(({ key, ...row }) => ({ ...row, _id: key })))
  }

  old.close()
  await Dexie.delete('my-app')
}
```

- The time field (`at` here) must be an RFC 3339 string. Dexie apps often keep `Date.now()` (ms): change it as above.
- You can keep the same name: ndb keeps its data in the IndexedDB database `ndb:<name>`, so the two do not mix.
