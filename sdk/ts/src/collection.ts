import { InvalidUpdateError, NotFoundError, StaleObjectError } from './errors.js'
import type { Ndb } from './ndb.js'
import { Query } from './query.js'
import type {
  AggregateOptions,
  AggregateResult,
  DeleteOptions,
  DeleteResult,
  Duration,
  ExpireResult,
  Fields,
  Filter,
  Input,
  InsertOptions,
  LockOptions,
  PitrInfo,
  RetryOptions,
  Row,
  Schema,
  SearchBody,
  SearchResult,
  SortSpec,
  UpdateByOptions,
  UpdateOps,
  UpdateOptions,
  UpdateResult,
  WatchEvent,
  WatchOptions,
  WriteResult,
  Where,
} from './types.js'
import { watchEvents } from './watch.js'
import { toWhere } from './where.js'

type UpdateAnswer = { matched: number; modified: number; doc?: Record<string, unknown> }

// One collection of the daemon. The first call declares it (PUT /{coll}) with
// the time, expires, index and unique settings of the schema. A name with a
// "*" at the end is a collection pattern ("logs-2026-*"): it reads every
// collection whose name starts with the prefix, declares nothing, and its
// writes fail with pattern_read_only.
export class Collection<F extends Fields> {
  private ensured?: Promise<void>

  constructor(
    readonly db: Ndb,
    readonly name: string,
    readonly schema: Schema<F>,
    private readonly sealed = false,
  ) {}

  // A handle on the same collection whose reads keep the encrypted fields
  // sealed ("ndb:e1:k1:..."): a list of secrets that shows none of them.
  encrypted(): Collection<F> {
    return new Collection(this.db, this.name, this.schema, true)
  }

  // The path of the collection, or of one of its actions ("_search").
  path(action?: string): string {
    const base = `/${encodeURIComponent(this.name)}`

    return action ? `${base}/${action}` : base
  }

  // The path of an action that answers documents, with decrypt=1 (or
  // decrypt=0 on an encrypted() handle). The daemon gives the plain value only
  // with decrypt=1 and the decrypt right.
  readPath(action: string): string {
    const path = this.path(action)

    return `${path}${path.includes('?') ? '&' : '?'}decrypt=${this.sealed ? 0 : 1}`
  }

  get isPattern(): boolean {
    return this.name.includes('*')
  }

  ready(): Promise<void> {
    if (this.isPattern) return Promise.resolve()

    this.ensured ??= this.db.transport.request<void>('PUT', this.path(), this.catalog()).catch((err: unknown) => {
      this.ensured = undefined

      throw err
    })

    return this.ensured
  }

  // One document (POST /{coll}/_doc), or many in one transaction, all or
  // nothing (POST /{coll}/_bulk). expireIn applies to every document.
  insert(doc: Input<F>, opts?: InsertOptions): Promise<WriteResult>
  insert(docs: Input<F>[], opts?: InsertOptions): Promise<WriteResult[]>
  async insert(docs: Input<F> | Input<F>[], opts: InsertOptions = {}): Promise<WriteResult | WriteResult[]> {
    if (!Array.isArray(docs) && opts.expireIn === undefined) {
      return this.send<WriteResult>('POST', '_doc', docs)
    }

    const list = Array.isArray(docs) ? docs : [docs]
    const out = await this.send<{ results: WriteResult[] }>('POST', '_bulk', { docs: list, expire_in: opts.expireIn })

    return Array.isArray(docs) ? out.results : out.results[0]!
  }

  // Writes a document by its _id: creates it when the _id is free, and
  // merges its fields into the stored document when it exists (the other
  // fields stay), like doc_as_upsert in Elasticsearch. No _id is an insert.
  async upsert(doc: Input<F>, opts: InsertOptions = {}): Promise<WriteResult> {
    return (await this.upsertAll([doc], opts))[0]!
  }

  // upsert for many documents in one transaction, all or nothing
  // (POST /{coll}/_bulk with upsert).
  async upsertAll(docs: Input<F>[], opts: InsertOptions = {}): Promise<WriteResult[]> {
    const out = await this.send<{ results: WriteResult[] }>('POST', '_bulk', { docs, expire_in: opts.expireIn, upsert: true })

    return out.results
  }

  // Applies ops to the document with this _id, in one atomic step
  // (POST /{coll}/_update/{id}). guard adds conditions on the same document,
  // such as { _v: 7 }: matched is 0 when it fails. Matching nothing is not an
  // error.
  async update(id: string, ops: UpdateOps<F>, opts: UpdateOptions<F> & { lock?: string } = {}): Promise<UpdateResult<F>> {
    const held = opts.lock ? `?lock=${encodeURIComponent(opts.lock)}` : ''

    const out = await this.send<UpdateAnswer>('POST', docPath('_update', id) + held, {
      query: opts.guard === undefined ? undefined : toWhere(opts.guard),
      update: checkOps(ops),
      upsert: opts.upsert,
      expire_in: opts.expireIn,
    })

    return this.updated(out)
  }

  // The optimistic lock with the retry done for you. Reads the document with
  // this _id, calls fn with it, and writes the fields that fn changed (set,
  // or deleted), guarded by the version it read. When another write came
  // first, it reads the document again and calls fn again, up to retries
  // times (default 5); then it throws StaleObjectError. So fn can run more
  // than once: when it has an effect outside ndb, use lock. An error from fn
  // stops it and nothing is written. A missing document is NotFoundError. It
  // returns the document as written.
  async withRetry(id: string, fn: (doc: Row<F>) => void | Promise<void>, opts: RetryOptions = {}): Promise<Row<F>> {
    const retries = Math.max(opts.retries ?? 5, 1)

    for (let attempt = 0; attempt < retries; attempt++) {
      if (attempt > 0) await sleep(attempt * 5 + Math.random() * 10)

      const doc = await this.get(id)

      if (doc === null) throw new NotFoundError('not_found', `${this.name} ${id}`, 404)

      const written = await this.change(id, doc, fn, { guard: { _v: doc._v } as Filter<F> })

      if (written) return written
    }

    throw new StaleObjectError('stale_object', `${this.name} ${id} changed on every try`, 409)
  }

  // The pessimistic lock (POST /{coll}/_lock/{id}). Takes the lock of the
  // document, calls fn with it, writes the fields that fn changed, and
  // releases the lock. While fn runs, no other caller holds the lock and no
  // other write changes the document: another lock waits (wait, default
  // 10 s, then LockedError) and a plain write waits for the release. So fn
  // runs once: use it when fn has an effect outside ndb (a payment, an
  // email). An error from fn writes nothing and releases the lock. A lock
  // held for longer than ttl (default 30 s) is gone: the write throws
  // LockExpiredError. A missing document is NotFoundError.
  async lock(id: string, fn: (doc: Row<F>) => void | Promise<void>, opts: LockOptions = {}): Promise<Row<F>> {
    const held = await this.send<{ token: string; doc: Record<string, unknown> }>('POST', docPath('_lock', id), {
      ttl: opts.ttl,
      wait: opts.wait,
    })

    try {
      const written = await this.change(id, this.decode(held.doc) as Row<F>, fn, { lock: held.token })

      if (written === null) throw new NotFoundError('not_found', `${this.name} ${id}`, 404)

      return written
    } finally {
      await this.send('POST', docPath('_unlock', id), { token: held.token }).catch(() => undefined)
    }
  }

  // A transaction of this collection (POST /{coll}/_tx). With ids, it first
  // locks those documents, all of them or none (POST /{coll}/_lock), and
  // gives them to fn by _id, read under the lock. fn records the writes with
  // tx.insert, tx.update and tx.delete; they are written when fn returns, all
  // of them or none, and the locks are released.
  //
  // A throw in fn writes nothing; throw new Rollback() to stop with no error.
  // A refused commit writes nothing: TxConflictError when an update or a
  // delete matches nothing (a missing document, or a stale version),
  // LockExpiredError when the locks outlived ttl (default 30 s: the time
  // limit of the transaction). wait is how long to wait for a document that
  // another caller holds (then LockedError). Reads inside fn see the stored
  // data, not the writes of the block.
  async transaction(
    ids: string[],
    fn: (tx: Tx<F>, docs: Record<string, Row<F>>) => void | Promise<void>,
    opts: LockOptions = {},
  ): Promise<void> {
    const tx = new Tx<F>()
    const docs: Record<string, Row<F>> = {}
    const tokens: string[] = []

    if (ids.length > 0) {
      const held = await this.send<{ token: string; docs: Record<string, unknown>[] }>('POST', '_lock', { ids, ttl: opts.ttl, wait: opts.wait })

      tokens.push(held.token)

      for (const raw of held.docs) {
        const doc = this.decode(raw) as Row<F>

        docs[doc._id] = doc
        tx.locked(doc)
      }
    }

    try {
      await fn(tx, docs)
    } catch (err) {
      await this.unlockAll(tokens)

      if (err instanceof Rollback) return

      throw err
    }

    if (tx.ops.length === 0) {
      await this.unlockAll(tokens)

      return
    }

    await this.send('POST', '_tx', { ops: tx.ops, locks: tokens, unlock: true })
  }

  private async unlockAll(tokens: string[]): Promise<void> {
    for (const token of tokens) {
      await this.send('POST', '_unlock', { token }).catch(() => undefined)
    }
  }

  // Calls fn with doc and writes the top-level fields that fn changed, in
  // one update with opts (a guard, or the token of a lock). It returns the
  // document as written (doc when fn changed nothing), or null when the
  // update matched nothing.
  private async change(id: string, doc: Row<F>, fn: (doc: Row<F>) => void | Promise<void>, opts: UpdateOptions<F> & { lock?: string }): Promise<Row<F> | null> {
    const before = structuredClone(doc)

    await fn(doc)

    const ops = changes(before, doc)

    if (ops === null) return doc

    const res = await this.update(id, ops as UpdateOps<F>, opts)

    return res.matched > 0 && res.doc ? res.doc : null
  }

  // The atomic update by query (POST /{coll}/_update_by_query): the daemon
  // matches and writes in one step on the newest state, so concurrent updates
  // never interleave. Without many it updates the first match; many updates
  // every match and needs _id or an indexed field in the query.
  async updateBy(query: Filter<F>, ops: UpdateOps<F>, opts: UpdateByOptions = {}): Promise<UpdateResult<F>> {
    const out = await this.send<UpdateAnswer>('POST', '_update_by_query', {
      query: toWhere(query),
      update: checkOps(ops),
      many: opts.many,
      upsert: opts.upsert,
      expire_in: opts.expireIn,
    })

    return this.updated(out)
  }

  // Deletes the document with this _id (DELETE /{coll}/_doc/{id}).
  delete(id: string): Promise<DeleteResult> {
    return this.send<DeleteResult>('DELETE', docPath('_doc', id))
  }

  // Deletes the first document the query matches, or every match with many
  // (POST /{coll}/_delete_by_query, same rule as updateBy).
  deleteBy(query: Filter<F>, opts: DeleteOptions = {}): Promise<DeleteResult> {
    return this.send<DeleteResult>('POST', '_delete_by_query', { query: toWhere(query), many: opts.many })
  }

  // Removes every document and keeps the definition and indexes. The cost
  // does not depend on the number of documents. Watch consumers get one event
  // with op "truncate".
  async truncate(): Promise<void> {
    await this.db.transport.request('POST', this.path('_truncate') + this.confirm())
  }

  // Removes the collection: its documents, its definition and the positions
  // of its watch consumers. The next call declares it again.
  async drop(): Promise<void> {
    this.ensured = undefined

    await this.db.transport.request('DELETE', this.path() + this.confirm())
  }

  // Gives the collection the name `to`: documents, indexes and watch positions
  // move with it. With replace, an existing `to` goes aside first; without it,
  // an existing `to` throws CollectionExistsError. This object keeps the old
  // name: open the collection again under `to`.
  async rename(to: string, opts: { replace?: boolean } = {}): Promise<void> {
    this.ensured = undefined

    await this.db.transport.request('POST', this.path('_rename'), { to, replace: opts.replace ?? false })
  }

  // Makes the collection `to` hold this collection as it was at `at`, from the
  // PITR window of the daemon (1 day by default). The source is not touched.
  // Throws PitrError out of the window, CollectionExistsError when `to`
  // exists.
  async restore(opts: { at: Date; to: string }): Promise<void> {
    await this.db.transport.request('POST', this.path('_restore'), { at: opts.at.toISOString(), to: opts.to })
  }

  // The PITR window of the collection: from when a restore reaches, and the
  // disk it holds.
  async pitr(): Promise<PitrInfo> {
    return await this.db.transport.request<PitrInfo>('GET', this.path('_pitr'))
  }

  private confirm(): string {
    return `?confirm=${encodeURIComponent(this.name)}`
  }

  // Makes a document expire, like EXPIRE in Redis: seconds or "30m". It throws
  // NotFoundError for a missing or expired document, and TtlError when the
  // schema has no expires field.
  expire(id: string, duration: Duration): Promise<ExpireResult> {
    return this.setExpiry(id, { in: duration })
  }

  expireAt(id: string, at: Date): Promise<ExpireResult> {
    return this.setExpiry(id, { at: at.toISOString() })
  }

  // Removes the expiry of a document (PERSIST in Redis).
  persist(id: string): Promise<WriteResult> {
    return this.send<WriteResult>('POST', docPath('_persist', id))
  }

  // The seconds left (rounded up), -1 when the document never expires, null
  // when it is missing or expired.
  async ttl(id: string): Promise<number | null> {
    const out = await orNull(this.send<{ ttl: number }>('GET', docPath('_ttl', id)))

    return out === null ? null : out.ttl
  }

  private async setExpiry(id: string, body: Record<string, unknown>): Promise<ExpireResult> {
    const out = await this.send<WriteResult & { expires_at: string }>('POST', docPath('_expire', id), body)

    return { _id: out._id, _v: out._v, expiresAt: new Date(out.expires_at) }
  }

  // The document with this _id, or null.
  async get(id: string): Promise<Row<F> | null> {
    const doc = await orNull(this.send<Record<string, unknown>>('GET', docPath('_doc', id)))

    return doc === null ? null : (this.decode(doc) as Row<F>)
  }

  // A search (POST /{coll}/_search). No query matches every document.
  query(w?: Where<F>): Query<F> {
    const q = new Query<F>(this)

    return w === undefined ? q : q.query(w)
  }

  // A query built elsewhere, such as from a search form: it is not
  // type-checked and is sent as is; the daemon validates it.
  rawQuery(w: Record<string, unknown>): Query<F> {
    return new Query<F>(this).rawQuery(w)
  }

  not(w: Where<F>): Query<F> {
    return new Query<F>(this).not(w)
  }

  or(...ws: Where<F>[]): Query<F> {
    return new Query<F>(this).or(...ws)
  }

  sort(spec: SortSpec<F>): Query<F> {
    return new Query<F>(this).sort(spec)
  }

  limit(n: number): Query<F> {
    return new Query<F>(this).limit(n)
  }

  skip(n: number): Query<F> {
    return new Query<F>(this).skip(n)
  }

  page(n: number, size: number): Query<F> {
    return new Query<F>(this).page(n, size)
  }

  after(token: string): Query<F> {
    return new Query<F>(this).after(token)
  }

  fields(...names: string[]): Query<F, Partial<Row<F>>> {
    return new Query<F>(this).fields(...names)
  }

  all(): Promise<Row<F>[]> {
    return new Query<F>(this).all()
  }

  // How many documents match (POST /{coll}/_count).
  count(w?: Where<F>): Promise<number> {
    return this.query(w).count()
  }

  first(): Promise<Row<F> | null> {
    return new Query<F>(this).first()
  }

  // The last row by _id (see Query.last).
  last(): Promise<Row<F> | null> {
    return new Query<F>(this).last()
  }

  // Every row, page by page.
  each(): AsyncGenerator<Row<F>> {
    return new Query<F>(this).each()
  }

  // Runs a whole search body built elsewhere, such as from a search form:
  // { query, sort, limit, after, count }. The body is sent as is (the daemon
  // validates it); rows are decoded like the rows of query().
  async search(body: SearchBody): Promise<SearchResult<Row<F>>> {
    await this.ready()

    const res = await this.db.transport.stream('POST', this.readPath('_search'), { ...body, versions: true })
    const rows: Row<F>[] = []

    for await (const raw of res.rows()) {
      rows.push(this.decode(raw as Record<string, unknown>) as Row<F>)
    }

    const relation = res.header('x-ndb-total-relation')

    return {
      rows,
      next: res.header('x-ndb-next') ?? '',
      total: Number(res.header('x-ndb-total') ?? 0),
      totalRelation: relation === 'eq' || relation === 'gte' ? relation : undefined,
    }
  }

  async aggregate<R = Record<string, unknown>>(
    pipeline: Record<string, unknown>[],
    opts: AggregateOptions = {},
  ): Promise<AggregateResult<R>> {
    await this.ready()

    const res = await this.db.transport.stream('POST', this.readPath('_aggregate'), { pipeline, ...opts })
    const rows: R[] = []

    for await (const row of res.rows()) {
      rows.push(row as R)
    }

    return { rows, next: res.header('x-ndb-next') ?? '', total: Number(res.header('x-ndb-total') ?? 0) }
  }

  async *watch(consumer: string, opts: WatchOptions<F> = {}): AsyncGenerator<WatchEvent<Row<F>>> {
    await this.ready()

    const body = { consumer, from: opts.from, limit: opts.limit, query: opts.query === undefined ? undefined : toWhere(opts.query) }
    const res = await this.db.transport.stream('POST', this.readPath('_watch'), body, opts.signal)

    for await (const ev of watchEvents(res.rows(), consumer)) {
      yield { ...ev, doc: ev.doc && (this.decode(ev.doc) as Row<F>) }
    }
  }

  async ack(event: Pick<WatchEvent<unknown>, 'consumer' | 'pos'>): Promise<void> {
    await this.send('POST', '_ack', { consumer: event.consumer, pos: event.pos })
  }

  // Rows, indexes, files and bytes (GET /{coll}/_stats).
  stats(): Promise<Record<string, unknown>> {
    return this.send('GET', '_stats')
  }

  // Seals the memtable and merges every segment (POST /{coll}/_compact).
  // It waits for the end, which takes minutes on a large collection; with
  // { wait: false } it answers at once with the state of the compaction,
  // which runs in the background.
  compact(opts: { wait?: boolean } = {}): Promise<Record<string, unknown>> {
    return this.send('POST', opts.wait === false ? '_compact' : '_compact?wait=true')
  }

  // The compaction that runs, or the last one that ended since the
  // collection opened (GET /{coll}/_compact).
  compactStatus(): Promise<Record<string, unknown>> {
    return this.send('GET', '_compact')
  }

  // Adds a secondary index and builds it in the background. Returns the
  // indexed fields.
  async ensureIndex(field: string): Promise<string[]> {
    return (await this.send<{ indexes: string[] }>('PUT', docPath('_indexes', field))).indexes
  }

  async dropIndex(field: string): Promise<string[]> {
    return (await this.send<{ indexes: string[] }>('DELETE', docPath('_indexes', field))).indexes
  }

  decode(raw: Record<string, unknown>): Record<string, unknown> {
    const out = { ...raw }

    for (const [name, def] of Object.entries(this.schema.fields)) {
      const v = out[name]

      if (def.type === 'date' && typeof v === 'string') {
        out[name] = new Date(v)
      }
    }

    return out
  }

  // Declares the collection on first use, then sends one request to
  // /{coll}/{action}.
  private async send<T = unknown>(method: 'GET' | 'POST' | 'PUT' | 'DELETE', action: string, body?: unknown): Promise<T> {
    await this.ready()

    return this.db.transport.request<T>(method, this.readPath(action), body)
  }

  private updated(out: UpdateAnswer): UpdateResult<F> {
    return { matched: out.matched, modified: out.modified, doc: out.doc && (this.decode(out.doc) as Row<F>) }
  }

  private catalog(): Record<string, unknown> {
    const entries = Object.entries(this.schema.fields)

    return {
      time: this.schema.time,
      expires_field: this.schema.expires,
      indexes: [...entries.filter(([, d]) => d.index).map(([n]) => n), ...(this.schema.indexes ?? []).map((f) => f.join(','))],
      unique: [...entries.filter(([, d]) => d.unique).map(([n]) => n), ...(this.schema.unique ?? []).map((f) => f.join(','))],
      encrypted: entries.filter(([, d]) => d.encrypted || d.blind).map(([n]) => n),
      blind: Object.fromEntries(entries.filter(([, d]) => d.blind).map(([n, d]) => [n, d.blind])),
    }
  }
}

function docPath(action: string, id: string): string {
  return `${action}/${encodeURIComponent(id)}`
}

// An operator key without "$" is a mistake, so it is refused before
// anything is sent.
function checkOps<O extends object>(ops: O): O {
  for (const key of Object.keys(ops)) {
    if (!key.startsWith('$')) {
      throw new InvalidUpdateError('invalid_update', `update operator "${key}" must start with $ (for example "$set")`)
    }
  }

  return ops
}

async function orNull<T>(p: Promise<T>): Promise<T | null> {
  try {
    return await p
  } catch (err) {
    if (err instanceof NotFoundError) {
      return null
    }

    throw err
  }
}

const lockSkip = new Set(['_id', '_v', '_coll'])

// changes are the $set and $unset of the top-level fields that differ, or
// null when nothing changed.
function changes(before: Record<string, unknown>, after: Record<string, unknown>): Record<string, Record<string, unknown>> | null {
  const set: Record<string, unknown> = {}
  const unset: Record<string, true> = {}

  for (const [k, v] of Object.entries(after)) {
    if (lockSkip.has(k) || v === undefined) continue

    if (!(k in before) || JSON.stringify(before[k]) !== JSON.stringify(v)) set[k] = v
  }

  for (const k of Object.keys(before)) {
    if (!lockSkip.has(k) && after[k] === undefined) unset[k] = true
  }

  const ops: Record<string, Record<string, unknown>> = {}

  if (Object.keys(set).length > 0) ops.$set = set

  if (Object.keys(unset).length > 0) ops.$unset = unset

  return Object.keys(ops).length > 0 ? ops : null
}

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms))
}

// Stops a transaction block: nothing is written and transaction resolves.
export class Rollback extends Error {
  constructor(message = 'rollback') {
    super(message)
    this.name = 'Rollback'
  }
}

interface TxOp {
  op: 'insert' | 'update' | 'delete'
  id?: string
  doc?: unknown
  query?: Record<string, unknown>
  update?: Record<string, Record<string, unknown>>
}

// The writes of a transaction block. Nothing is sent until the block ends.
export class Tx<F extends Fields> {
  readonly ops: TxOp[] = []
  private readonly before = new Map<string, Record<string, unknown>>()

  // Records the insert of doc. A doc without _id gets one from the daemon.
  insert(doc: Input<F>): void {
    this.ops.push({ op: 'insert', doc })
  }

  // Records the write of row. A document that the transaction locked gets
  // the fields that changed since the lock; any other gets all its fields,
  // guarded by its _v: a document that changed since it was read fails the
  // transaction (TxConflictError).
  update(row: Row<F>): void {
    const before = this.before.get(row._id)

    if (before) {
      const ops = changes(before, row as Record<string, unknown>)

      this.before.set(row._id, structuredClone(row) as Record<string, unknown>)

      if (ops) this.ops.push({ op: 'update', id: row._id, update: ops })

      return
    }

    const set = Object.fromEntries(Object.entries(row).filter(([k, v]) => !lockSkip.has(k) && v !== undefined))

    this.ops.push({ op: 'update', id: row._id, update: { $set: set }, query: row._v ? { _v: row._v } : undefined })
  }

  // Records the delete of the document with this _id. A missing document
  // fails the transaction (TxConflictError).
  delete(id: string): void {
    this.ops.push({ op: 'delete', id })
  }

  // Keeps a locked document as it was, for update.
  locked(row: Row<F>): void {
    this.before.set(row._id, structuredClone(row) as Record<string, unknown>)
  }
}
