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
    await todos.search({ query: { done: false, at: { $gte: 'now-7d/d' } }, sort: { at: -1 }, size: 50 });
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
Ndb, Collection          insert, upsert, get, update, updateBy, delete, deleteBy, search, count, aggregate, watch
query engine             filter, sort, project, write operators, aggregate, date math, planner (a port of the daemon)
Store contract           docs, index keys, meta, all in one tx
IndexedDbStore | SqliteStore (+ driver) | MemoryStore
```

The engine is written once. A store only keeps documents and index keys, and
answers a range of keys. So the answer is the same on every store.

### Store contract

```ts
interface StoreTx {
  get(coll, id): Promise<Rec | undefined>        // Rec = { id, seq, v, doc }
  put(coll, rec): Promise<void>
  delete(coll, id): Promise<void>
  all(coll): Promise<Rec[]>
  clear(coll): Promise<void>
  ixAdd(coll, field, key, id) / ixRemove(...)
  ixRange(coll, field, lo, hi): Promise<string[]> // lo <= key < hi
  ixClear(coll, field?)
  getMeta(key) / setMeta(key, value)
}

interface Store {
  open(name): Promise<void>
  tx<T>(write: boolean, fn: (t: StoreTx) => Promise<T>): Promise<T>  // all or nothing, one at a time
  close(): Promise<void>
  destroy(): Promise<void>
}
```

- Three fixed tables (IndexedDB object stores) hold every collection: `docs`
  (c, id), `ix` (c, f, k, id) and `meta` (k). A new collection or index
  needs no schema change and no IndexedDB version upgrade.
- An index key is a string whose order is the value order: a type character,
  then 16 hex digits for a number (float bits), fixed-width digits for a time,
  the text for a string. A compound key joins its parts with `\x01`.
- The planner: `_id` → an equality or `$in` on the first field of an index →
  a number or time range on an index → read the whole collection. The full
  filter always runs on the candidates.
- `meta` keeps the insertion counter of each collection (no sort = insertion
  order) and the indexes that are built. A missing index is built at the first
  call; one that left the definition is removed.

A shared test suite (`test/store.contract.ts`) runs against every store.
A new store is done when it passes.

### SQLite

`SqliteStore` has the same three tables (`ndb_docs`, `ndb_ix`, `ndb_meta`).
A driver is only:

```ts
interface SqliteDriver {
  all(sql: string, params?: unknown[]): Promise<Record<string, unknown>[]>
  run(sql: string, params?: unknown[]): Promise<void>
  close(): Promise<void>
}
```

The transaction is `BEGIN IMMEDIATE` / `COMMIT` / `ROLLBACK`. The app passes
the native module (`new ExpoSqliteStore(SQLite)`, `new OpSqliteStore({ open })`),
so the package imports no native code. The tests run `SqliteStore` on
`node:sqlite` (Node 24), so CI needs no phone and no native dependency.

### Documents and ids

- `_id`: a string; a UUIDv7 when missing, as in the daemon. Made with
  `crypto.getRandomValues` when there is one, else `Math.random` (Hermes);
  the `id` option takes another generator.
- `_v`: the version, 1 at insert, `+1` on each write that changes the
  document; `update(id, ops, { guard: { _v } })` writes only at that version.
  Stage 2 needs it.

### What v1 does

| Area | In v1 |
|---|---|
| Writes | `insert` (one or many), `upsert`, `upsertAll`, `update` by id (`guard`, `upsert`, `expireIn`), `updateBy` and `deleteBy` (`many`, `upsert`), `delete`, `truncate`, `drop` |
| Filters | every filter of the daemon, dotted fields, `$regex` (RE2 rules), date math (`now-7d/d`) on the time field |
| Search | the body of `_search`: `query`, `sort`, `fields`, `limit`, `skip`, `after`, `count`, `versions`, `per` |
| Updates | `$set $setOnInsert $unset $inc $push ($each) $pull $min $max` |
| Aggregate | the pipeline of the daemon (one `$group`, `$unwind`, `$having`, `$dateTrunc` with a timezone), with no `$lookup` |
| Indexes | one field and compound (`"account_id,at"`); `unique` |
| TTL | `ttl`, `retention` and `expiresField` hide at read time; a sweep deletes at open and every `sweepEvery` ms |
| Watch | `collection.watch(filter, fn)` for the changes of this `Ndb` and of the other tabs (`BroadcastChannel`) |

The proof is `spec/cases`: every case passes on every store (`skip.json` is
empty). Not in v1: `$lookup`, collection patterns (`logs-*`), databases,
blobs, encrypted and blind fields, streams, watch with `ack`.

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
- A write is in the store when its promise resolves: there is nothing to
  write on `pagehide` or on `AppState` `background`.

## Epics (tests first)

### E1 — Package and CI

- [x] `sdk/offline` with pnpm, tsup (ESM + CJS + types), the subpath `exports`, the ESLint rules of the repo.
- [x] `ci.yml`: one job (install, lint, typecheck, test, build), cheap like the `sdk/ts` job.
- [x] `scripts/release.sh`: `sdk/offline/package.json` in `VERSION_FILES` and in the `trap`.
- [x] `publish.yml`: an `npm (@ndbcorp/offline)` job with the secret `NPM_TOKEN` (the same token publishes `@thadeu` and `@ndbcorp`) (skip a version that is on npm; `--access public`).

### E2 — Store contract, MemoryStore, IndexedDbStore

- [x] The contract suite; `MemoryStore` passes it.
- [x] `IndexedDbStore` passes it (`fake-indexeddb` in the tests), with the three fixed object stores.
- [x] No IndexedDB (a private window, an old browser, a server): the first call throws `no_store`; the app can pass `MemoryStore`.

### E3 — Query engine and the shared cases

- [x] A runner that loads `spec/cases` (find and aggregate) and runs each case against every store.
- [x] `skip.json`: each case not supported, with the reason; a skipped case runs as `it.fails`, so CI fails when it passes. The list is empty.
- [x] Filters, sort, fields, cursor, count, `per`, `versions`.
- [x] Write operators; `_v` and the `guard`.
- [x] The planner: `_id`, an equality or `$in` on the first field of an index, a number or time range; a scan for the rest.
- [x] Aggregate stages and accumulators; `$dateTrunc`; date math.
- [x] Error codes with the same names as the daemon (`invalid_query`, `duplicate_id`, `unique_violation`, ...).

### E4 — SQLite

- [x] `SqliteStore` + a `node:sqlite` driver for the tests; passes the contract and the shared cases.
- [x] `ExpoSqliteStore` and `OpSqliteStore` (only the driver). A small Expo app in `examples/offline-expo` (not in CI) to check them on a phone.

### E5 — Watch, TTL, React

- [x] `watch` with a filter; `BroadcastChannel` between tabs.
- [x] TTL: hidden at read time, deleted at open and on a timer; a test with a fake clock.
- [x] `NdbProvider`, `useSearch`, `useDoc`, `useAggregate` (tests with React Testing Library); the SSR test (render on the server with no IndexedDB).

### E6 — First user: the Dev Tools of Ndb Cloud

- [x] Replace Dexie in `packages/ds/src/keep.js` of ndb-cloud: the text of the editor in a `kv` collection, the history in a `history` collection with an index and a `ttl`; the old Dexie data is copied once (ndb-cloud branch `feat/offline-keep`; it uses a local link until the package is on npm).
- [x] Search in the history popup with a filter (by server, by path).

### E7 — Docs

- [x] `docs/dev/clients/offline.md`: install, web, Next.js, Expo, React Native with no Expo, the operators, what is not in v1.
- [x] A migration page from Dexie (`docs/dev/clients/offline-dexie.md`).
- [x] `docs-site/llms-agents.md`, `llms-offline.txt` and the README.
- [x] `CLAUDE.md`: the repo map row and the rule of the exception.

## Exit criteria

- [x] Every store passes the contract suite.
- [x] `MemoryStore`, `IndexedDbStore` and `SqliteStore` pass the same set of `spec/cases`; each skip has a reason (there are none).
- [ ] The Dev Tools of Ndb Cloud runs on `@ndbcorp/offline` with no Dexie.
- [ ] The Expo example runs on a phone (checked by hand once).
- [ ] `@ndbcorp/offline` is published by the normal release, with the version of ndb.
- [x] The core has no runtime dependency; a web app that imports only the core and `indexeddb` loads less than 30 kB gzip (17.8 kB, esbuild minify).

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
