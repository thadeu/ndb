# M35 — Offline: ndb in the browser and on the phone

Status: not started · Release: minor (`tag(minor):`) · Depends on: M15 (API 1.0), `spec/cases` · Docs: `docs/dev/clients/offline.md` (new), `docs-site/llms-agents.md`

## Goal

A local database with the ndb query language, for web apps (IndexedDB) and
React Native apps (SQLite, with and without Expo). It replaces Dexie: the
same filters, sort, updates and aggregate as the daemon, on the device.

    import Ndb from '@ndbcorp/offline';

    const db = new Ndb('my-app');
    const todos = db.collection('todos', { indexes: ['done', 'at'], ttl: '90d' });

    await todos.insert({ title: 'Buy coffee', done: false });
    await todos.search({ query: { done: false, at: { $gte: 'now-7d/d' } }, sort: [{ at: 'desc' }], size: 50 });
    await todos.aggregate([{ $group: { _id: '$done', n: { $sum: 1 } } }]);

Two stages, two products:

1. **Stage 1 (this milestone):** the local database. Free, open source,
   useful alone.
2. **Stage 2 (a later milestone, M36):** sync with an ndb server (Ndb
   Cloud): offline first, writes go up when the device is online. Only the
   open questions are in this plan (see the end).

## Scope

- **Code:** `sdk/offline` in this repo. **Package:** `@ndbcorp/offline` on
  npm. The version is the version of ndb (`scripts/release.sh`).
- **The daemon, the HTTP API and the other SDKs do not change.**
  `@thadeu/ndb` (the HTTP client) stays as it is.
- **An exception to "the daemon owns meaning".** This is the only SDK that
  runs filters itself. The rule that keeps it the same as the daemon:
  `spec/cases` runs against it in CI, like against the daemon. A case it
  can not pass is in a skip list with a reason, and the list only gets
  shorter. `CLAUDE.md` gets this rule.
- **TypeScript, no runtime dependency in the core.** React, Expo SQLite and
  op-sqlite are optional `peerDependencies`.

## Design

### Package

| Import | What | Where it runs |
|---|---|---|
| `@ndbcorp/offline` | `Ndb` (default export), the query engine, `SqliteStore`, the `Store` contract | everywhere |
| `@ndbcorp/offline/indexeddb` | `IndexedDbStore` (the default in a browser) | web |
| `@ndbcorp/offline/expo-sqlite` | `ExpoSqliteStore` (driver for `expo-sqlite`; also in Expo Go) | Expo |
| `@ndbcorp/offline/op-sqlite` | `OpSqliteStore` (driver for `@op-engineering/op-sqlite`) | React Native with no Expo (or an Expo dev build) |
| `@ndbcorp/offline/memory` | `MemoryStore` | tests, SSR |
| `@ndbcorp/offline/react` | `NdbProvider`, `useSearch`, `useDoc`, `useAggregate` | React, Next.js, React Native |

Names: classes in PascalCase with the `Store` suffix (no clash with the
`indexedDB` global); methods in camelCase. No localStorage store: about
5 MB per site, sync calls, no index. No Stimulus helpers until an app needs
them.

### Layers

```
Ndb, Collection          insert, put, get, update, delete, search, count, aggregate, watch
query engine             filter, sort, project, update operators, aggregate, date math, planner
Store contract           get, put, delete, scan(index, range), tx
IndexedDbStore | SqliteStore (+ driver) | MemoryStore
```

The engine is written once. A store only keeps documents and answers a scan
by one index, with a range. So the answer is the same on every store.

### Store contract

```ts
interface Store {
  open(name: string, schema: Schema): Promise<void>
  get(coll: string, id: string): Promise<Doc | null>
  put(coll: string, docs: Doc[]): Promise<void>
  delete(coll: string, ids: string[]): Promise<void>
  scan(coll: string, opts: { index?: string, range?: Range, reverse?: boolean }): AsyncIterable<Doc>
  tx<T>(colls: string[], fn: () => Promise<T>): Promise<T>
  close(): Promise<void>
}
```

A shared test suite (`test/store.contract.ts`) runs against every store.
A new store is done when it passes.

### SQLite

`SqliteStore` makes one table per collection (`_id TEXT PRIMARY KEY, doc
TEXT`) and one expression index per collection index:
`CREATE INDEX ... ON todos(json_extract(doc, '$.done'))`. Expo SQLite and
op-sqlite both ship SQLite with JSON1. A driver is only:

```ts
interface SqliteDriver {
  execute(sql: string, params: unknown[]): Promise<Row[]>
  transaction<T>(fn: () => Promise<T>): Promise<T>
}
```

The tests run `SqliteStore` with a Node driver (`better-sqlite3`, a dev
dependency), so CI needs no phone.

### Documents and ids

- `_id`: UUIDv7, as in the daemon. Made with no `crypto` call (Hermes has
  no `crypto.getRandomValues` with no polyfill); the `id` option takes
  another generator.
- `_v`: the version, `+1` on each write; `update` with `if_v` fails on a
  wrong version (the same guard as the daemon). Stage 2 needs it.
- `_ts`: the time of the write.

### What v1 does

| Area | In v1 |
|---|---|
| Writes | `insert`, `put` (upsert by `_id`), `update` by id and by filter, `delete` by id and by filter, a bulk of all these |
| Filters | `$eq $ne $gt $gte $lt $lte $in $nin $exists $regex $elemMatch $and $or $not $size`, dotted fields, date math (`now-7d/d`) |
| Search | `query`, `sort`, `size`, `fields`, `after` (cursor), `count` |
| Updates | `$set $unset $inc $push $pull $addToSet` |
| Aggregate | `$match $group $sort $limit $skip $project $unwind $count $dateTrunc`, accumulators `$sum $avg $min $max $first $last $push` |
| Indexes | one field and compound (`"account_id,at"`); unique keys |
| TTL | `ttl` on a collection; expired documents are removed at open and every few minutes |
| Watch | `collection.watch(filter, fn)` for the changes made in this `Ndb` (and in other tabs: `BroadcastChannel` on the web) |

The exact list of operators is the one of the `spec/cases` that pass. Not
in v1: `lookup`, collection patterns (`logs-*`), encrypted and blind
fields, streams, transactions with locks, segments, the WAL.

### React

```jsx
'use client';

import { NdbProvider, useSearch } from '@ndbcorp/offline/react';

function OpenTodos() {
  const { rows, loading } = useSearch('todos', { query: { done: false }, sort: [{ at: 'desc' }] });

  if (loading) return <Spinner />;

  return rows.map((todo) => <Todo key={todo._id} todo={todo} />);
}
```

- The hooks read with `useSyncExternalStore` and run again on a `watch`
  change that matches: a write in any part of the app updates the screen.
- **Next.js:** `new Ndb()` does not touch IndexedDB until the first call,
  so the module can be imported on the server. On the server render the
  hooks give `loading: true` (no hydration mismatch).
- **React Native:** the same hooks; only the `store` changes.
- On the web, pending writes are written on `pagehide`; on React Native,
  on `AppState` `background`.

## Epics (tests first)

### E1 — Package and CI

- [ ] `sdk/offline` with pnpm, tsup (ESM + types), the subpath `exports`, the ESLint rules of the repo.
- [ ] `ci.yml`: one job (install, lint, typecheck, test, build), cheap like the `sdk/ts` job.
- [ ] `scripts/release.sh`: `sdk/offline/package.json` in `VERSION_FILES` and in the `trap`.
- [ ] `publish.yml`: an `npm (@ndbcorp/offline)` job like the `@thadeu/ndb` one (skip a version that is on npm; `--access public`).

### E2 — Store contract, MemoryStore, IndexedDbStore

- [ ] The contract suite; `MemoryStore` passes it.
- [ ] `IndexedDbStore` passes it (`fake-indexeddb` in the tests). An object store per collection, an IndexedDB index per collection index (compound as an array key path).
- [ ] No IndexedDB (a private window, an old browser): a clear error, or `MemoryStore` with `fallback: 'memory'`.

### E3 — Query engine and the shared cases

- [ ] A runner that loads `spec/cases/find` and `spec/cases/aggregate` and runs each case against `MemoryStore` and `IndexedDbStore`.
- [ ] `skip.json`: each case not supported, with the reason. CI fails when a skipped case passes (so the list gets shorter).
- [ ] Filters, sort, fields, cursor, count.
- [ ] Update operators; `_v` and `if_v`.
- [ ] The planner: use an index for equality and a range on its first field, scan for the rest.
- [ ] Aggregate stages and accumulators; `$dateTrunc`; date math.
- [ ] Error codes with the same names as the daemon (`invalid_query`, `conflict`, `duplicate_key`, ...).

### E4 — SQLite

- [ ] `SqliteStore` + a `better-sqlite3` driver for the tests; passes the contract and the shared cases.
- [ ] `ExpoSqliteStore` and `OpSqliteStore` (only the driver). A small Expo example app in `examples/` (not in CI) to check them on a phone.

### E5 — Watch, TTL, React

- [ ] `watch` with a filter; `BroadcastChannel` between tabs.
- [ ] TTL: removed at open and on a timer; a test with a fake clock.
- [ ] `NdbProvider`, `useSearch`, `useDoc`, `useAggregate` (tests with React Testing Library); the SSR test (render on the server with no IndexedDB).

### E6 — First user: the Dev Tools of Ndb Cloud

- [ ] Replace Dexie in `packages/ds/src/keep.js` of ndb-cloud: the text of the editor in a `kv` collection, the history in a `history` collection with indexes and a `ttl`.
- [ ] Search in the history popup with a filter (by server, by path).

### E7 — Docs

- [ ] `docs/dev/clients/offline.md`: install, web, Next.js, Expo, React Native with no Expo, the operators, what is not in v1.
- [ ] A migration page from Dexie (table to collection, `where` to `query`, `liveQuery` to `useSearch`).
- [ ] `docs-site/llms-agents.md` and the README.
- [ ] `CLAUDE.md`: the repo map row and the rule of the exception.

## Exit criteria

- [ ] Every store passes the contract suite.
- [ ] `MemoryStore`, `IndexedDbStore` and `SqliteStore` pass the same set of `spec/cases`; each skip has a reason.
- [ ] The Dev Tools of Ndb Cloud runs on `@ndbcorp/offline` with no Dexie.
- [ ] The Expo example runs on a phone (checked by hand once).
- [ ] `@ndbcorp/offline` is published by the normal release, with the version of ndb.
- [ ] The core has no runtime dependency; a web app that imports only the core and `indexeddb` loads less than 30 kB gzip.

## Out of scope

- Sync with a server (stage 2, M36).
- `lookup`, collection patterns, encryption, streams, locks.
- Stimulus and other framework helpers (when an app needs them).
- Moving `@thadeu/ndb` to `@ndbcorp`.

## Stage 2 (M36): open questions for the sync

Only questions, to decide before M36 starts.

- **Tokens per user.** A token in a web or phone app is public. One token
  for all users lets each user read every user's data. The sync needs a
  short token, made by the backend of the app (or Clowk), with a fixed
  filter (`{ owner_id: "u_123" }`) that the server adds to each read and
  write of the listed collections. Does the daemon get scoped tokens, or
  does Ndb Cloud put a proxy in front of it?
- **Push.** Local writes go to an outbox; the lib sends them with
  `_bulk` (with `if_v`), with retries and a backoff.
- **Pull.** `watch` with a consumer position per device (consumer name =
  device id). Who removes the positions of devices that do not come back?
- **Conflicts.** Last writer wins on `_v`, or a conflict that the app
  resolves (`onConflict(local, remote)`)? Per collection?
- **First load.** A device with no data: a `_search` by pages, then the
  watch from the position at the start of the load.
- **Online.** `navigator.onLine` on the web; on React Native the app gives
  an `online` source (for example `@react-native-community/netinfo`), so
  the lib needs no other dependency.
- **Price.** The sync is a feature of Ndb Cloud: per device, per request,
  or in the plan?
