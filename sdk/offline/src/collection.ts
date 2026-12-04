/**
 * One collection on the device. The methods have the names and the answers
 * of @thadeu/ndb (insert, upsert, update, updateBy, delete, deleteBy,
 * get, search, count, aggregate), and the query language of the daemon.
 */

import { FindPipeline, type Page, parseAggregate } from './agg.js'
import { Query as QueryBuilder } from './builder.js'
import { NdbError } from './errors.js'
import { SEP, docKeys, encodeKey, rangeable, uniqueKeys } from './keys.js'
import type { Ndb } from './ndb.js'
import { WRITE_OPS, applyOps, checkDollarKeys, checkFilter, compileOps, setPath, structuredCopy } from './ops.js'
import { type Pos, type Query, type QueryOptions, expiredWhere, parseQuery, parseWhere, perKey, project, elements } from './query.js'
import type { Rec, StoreTx } from './store.js'
import { parseDuration } from './util.js'
import { type Doc, isObject, formatTime, instantOf } from './value.js'

/** The definition of a collection, as in the daemon's catalog. */
export interface CollectionDef {
  // The time field: RFC 3339 strings compare as time; ttl and retention use it.
  time?: string

  // A document expires this long after its time field ("30d", "12h").
  ttl?: string

  // Documents older than this, by the time field, are not returned.
  retention?: string

  // A field with the instant a document expires (RFC 3339 or unix seconds).
  expiresField?: string

  // Fields with an index: "status", or a compound "account_id,at".
  indexes?: string[]

  // Fields whose values two documents can not share (they get an index).
  unique?: string[]
}

export interface WriteResult {
  _id: string
  _v: number
}

export interface UpdateResult {
  matched: number
  modified: number
  doc?: Doc
}

export interface DeleteResult {
  deleted: number
}

export interface SearchBody {
  query?: Doc
  fields?: string[]
  sort?: Record<string, 1 | -1>
  limit?: number
  skip?: number
  after?: string
  count?: boolean
  versions?: boolean
  per?: { field: string; limit: number }
}

export interface SearchResult<R = Doc> {
  rows: R[]
  next: string
  total: number
}

export interface AggregateOptions {
  limit?: number
  skip?: number
  after?: string
  count?: boolean
}

export interface InsertOptions {
  // Every document expires this long from now; needs expiresField.
  expireIn?: number | string
}

export interface UpdateOptions {
  // Extra conditions on the same document, such as { _v: 7 }.
  guard?: Doc

  // Create the document when it is missing.
  upsert?: boolean

  expireIn?: number | string
}

export interface ManyOptions {
  many?: boolean
  upsert?: boolean
  expireIn?: number | string
}

/** A change of a collection, given to watch. */
export interface Change {
  op: 'insert' | 'update' | 'delete' | 'truncate'
  coll: string
  _id?: string
  _v?: number

  // The document after the write; for a delete, the one before it.
  doc?: Doc
}

interface Hit {
  rec: Rec
  pos: Pos
}

export class Collection {
  readonly name: string
  private def: CollectionDef
  private prepared: Promise<void> | null = null

  // The insertion counter of each open write transaction.
  private seqs = new WeakMap<StoreTx, number>()

  constructor(
    private db: Ndb,
    name: string,
    def: CollectionDef = {},
  ) {
    if (!name || name.includes(SEP) || name.includes('\x00')) {
      throw new NdbError('invalid_name', 'bad collection name "' + name + '"')
    }

    this.name = name
    this.def = def
  }

  /** define changes the definition; the indexes follow at the next call. */
  define(def: CollectionDef): void {
    this.def = def
    this.prepared = null
  }

  get definition(): CollectionDef {
    return this.def
  }

  // Reads.

  async get(id: string): Promise<Doc | null> {
    await this.prepare()

    return this.db.tx(false, async (t) => {
      const rec = await t.get(this.name, id)

      return rec && this.visible(rec.doc) ? withVersion(rec) : null
    })
  }

  /** A search built step by step (see builder.ts). No filter matches every document. */
  query(filter?: Doc): QueryBuilder {
    const q = new QueryBuilder(this)

    return filter === undefined ? q : q.query(filter)
  }

  not(filter: Doc): QueryBuilder {
    return new QueryBuilder(this).not(filter)
  }

  or(...filters: Doc[]): QueryBuilder {
    return new QueryBuilder(this).or(...filters)
  }

  sort(spec: Record<string, 1 | -1>): QueryBuilder {
    return new QueryBuilder(this).sort(spec)
  }

  limit(n: number): QueryBuilder {
    return new QueryBuilder(this).limit(n)
  }

  skip(n: number): QueryBuilder {
    return new QueryBuilder(this).skip(n)
  }

  page(n: number, size: number): QueryBuilder {
    return new QueryBuilder(this).page(n, size)
  }

  after(token: string): QueryBuilder {
    return new QueryBuilder(this).after(token)
  }

  fields(...names: string[]): QueryBuilder {
    return new QueryBuilder(this).fields(...names)
  }

  all(): Promise<Doc[]> {
    return new QueryBuilder(this).all()
  }

  first(): Promise<Doc | null> {
    return new QueryBuilder(this).first()
  }

  /** The last document by _id (see Query.last). */
  last(): Promise<Doc | null> {
    return new QueryBuilder(this).last()
  }

  /** Every document, page by page. */
  each(): AsyncGenerator<Doc> {
    return new QueryBuilder(this).each()
  }

  /** search runs a search body of the daemon: { query, sort, fields, limit, skip, after, count, per }. */
  async search<R = Doc>(body: SearchBody = {}): Promise<SearchResult<R>> {
    await this.prepare()

    return this.db.tx(false, (t) => this.searchIn(t, body)) as Promise<SearchResult<R>>
  }

  async count(query: Doc = {}): Promise<number> {
    return (await this.search({ query, count: true, limit: 1 })).total
  }

  async aggregate<R = Doc>(pipeline: Doc[], opts: AggregateOptions = {}): Promise<SearchResult<R>> {
    return this.aggregateBody({ pipeline, ...opts }) as Promise<SearchResult<R>>
  }

  /** aggregateBody runs a whole aggregate body of the daemon. */
  async aggregateBody(body: unknown): Promise<SearchResult> {
    await this.prepare()

    const p = parseAggregate(body, this.queryOptions())

    if (p instanceof FindPipeline) {
      return this.db.tx(false, (t) => p.run((b) => this.searchIn(t, b)))
    }

    return this.db.tx(false, async (t) => {
      this.hide(p.query)

      const table = p.table()

      for (const rec of await this.candidates(t, p.query)) {
        if (!p.query.match(rec.doc)) {
          continue
        }

        const pos: Pos = { keys: p.query.sortKeys(rec.doc), id: rec.id, seq: rec.seq }

        if (p.unwind) {
          p.expand(rec.doc, (vals, elem) => table.add(vals, pos, elem))
        } else {
          table.add(p.values(rec.doc), pos)
        }
      }

      return p.finish(table.rows())
    })
  }

  private async searchIn(t: StoreTx, body: unknown): Promise<Page> {
    const q = parseQuery(body ?? {}, this.queryOptions())

    this.hide(q)

    const cur = q.after !== '' ? q.decodeCursor(q.after) : null
    let hits: Hit[] = []

    for (const rec of await this.candidates(t, q)) {
      if (!q.match(rec.doc)) {
        continue
      }

      const pos: Pos = { keys: q.sortKeys(rec.doc), id: rec.id, seq: rec.seq }

      if (cur && q.cmp(pos, cur) <= 0) {
        continue
      }

      hits.push({ rec, pos })
    }

    hits.sort((a, b) => q.cmp(a.pos, b.pos))

    if (q.per) {
      hits = perRows(q, hits)
    }

    const total = hits.length
    let page = hits.slice(Math.min(q.skip, hits.length))
    const more = q.limit > 0 && page.length > q.limit

    if (more) {
      page = page.slice(0, q.limit)
    }

    const rows = page.map((h) => {
      const doc = project(q.fields, h.rec.doc)

      return q.versions ? withVersion({ ...h.rec, doc }) : doc
    })

    return { rows, next: more ? q.encodeCursor(page[page.length - 1]!.pos) : '', total }
  }

  // Writes.

  insert(doc: Doc, opts?: InsertOptions): Promise<WriteResult>
  insert(docs: Doc[], opts?: InsertOptions): Promise<WriteResult[]>
  async insert(docs: Doc | Doc[], opts: InsertOptions = {}): Promise<WriteResult | WriteResult[]> {
    const list = Array.isArray(docs) ? docs : [docs]
    const out = await this.bulk(list, false, opts)

    return Array.isArray(docs) ? out : out[0]!
  }

  /** upsert creates the document, or merges its top-level fields into the stored one. */
  async upsert(doc: Doc, opts: InsertOptions = {}): Promise<WriteResult> {
    return (await this.bulk([doc], true, opts))[0]!
  }

  async upsertAll(docs: Doc[], opts: InsertOptions = {}): Promise<WriteResult[]> {
    return this.bulk(docs, true, opts)
  }

  private async bulk(docs: Doc[], upsert: boolean, opts: InsertOptions): Promise<WriteResult[]> {
    if (docs.length === 0) {
      throw new NdbError('invalid_request', 'docs needs at least one document')
    }

    await this.prepare()

    const expires = this.expiresAt(opts.expireIn)

    return this.write(async (t, changes) => {
      const out: WriteResult[] = []

      for (const input of docs) {
        const doc = this.checkDoc(input)

        if (expires !== undefined) {
          doc[this.def.expiresField!] = expires
        }

        const id = doc._id as string
        const old = await t.get(this.name, id)

        if (old && !upsert) {
          throw new NdbError('duplicate_id', '_id "' + id + '" exists')
        }

        const merged = old ? { ...old.doc, ...doc } : doc
        const rec = await this.save(t, old, merged)

        changes.push({ op: old ? 'update' : 'insert', coll: this.name, _id: id, _v: rec.v, doc: withVersion(rec) })
        out.push({ _id: id, _v: rec.v })
      }

      return out
    })
  }

  /** update applies ops to the document with this _id, in one step. */
  async update(id: string, update: Doc, opts: UpdateOptions = {}): Promise<UpdateResult> {
    const ops = compileOps(update)

    await this.prepare()

    const guard = opts.guard ? this.guardQuery(opts.guard) : null
    const expires = this.expiresAt(opts.expireIn)

    return this.write(async (t, changes) => {
      const old = await t.get(this.name, id)

      if (!old || !this.visible(old.doc)) {
        if (!opts.upsert) {
          return { matched: 0, modified: 0 }
        }

        return this.create(t, changes, { _id: id }, ops, expires)
      }

      if (guard && !guard.match({ ...old.doc, _v: old.v })) {
        return { matched: 0, modified: 0 }
      }

      return this.change(t, changes, old, ops, expires)
    })
  }

  /** updateBy updates the first match of query, or every match with many. */
  async updateBy(query: Doc, update: Doc, opts: ManyOptions = {}): Promise<UpdateResult> {
    const q = this.filterQuery(query, opts.many === true)
    const ops = compileOps(update)

    await this.prepare()

    const expires = this.expiresAt(opts.expireIn)

    return this.write(async (t, changes) => {
      const hits = await this.matches(t, q, opts.many === true)

      if (hits.length === 0) {
        if (!opts.upsert) {
          return { matched: 0, modified: 0 }
        }

        return this.create(t, changes, equalities(query), ops, expires)
      }

      let modified = 0
      let last: UpdateResult = { matched: 0, modified: 0 }

      for (const rec of hits) {
        last = await this.change(t, changes, rec, ops, expires)
        modified += last.modified
      }

      if (opts.many) {
        return { matched: hits.length, modified }
      }

      return last
    })
  }

  async delete(id: string): Promise<DeleteResult> {
    await this.prepare()

    return this.write(async (t, changes) => {
      const old = await t.get(this.name, id)

      if (!old) {
        return { deleted: 0 }
      }

      await this.remove(t, old)
      changes.push({ op: 'delete', coll: this.name, _id: id, _v: old.v, doc: withVersion(old) })

      return { deleted: 1 }
    })
  }

  /** deleteBy deletes the first match of query, or every match with many. */
  async deleteBy(query: Doc, opts: { many?: boolean } = {}): Promise<DeleteResult> {
    const q = this.filterQuery(query, opts.many === true)

    await this.prepare()

    return this.write(async (t, changes) => {
      const hits = await this.matches(t, q, opts.many === true)

      for (const rec of hits) {
        await this.remove(t, rec)
        changes.push({ op: 'delete', coll: this.name, _id: rec.id, _v: rec.v, doc: withVersion(rec) })
      }

      return { deleted: hits.length }
    })
  }

  /** truncate removes every document and keeps the definition. */
  async truncate(): Promise<void> {
    await this.prepare()
    await this.write(async (t, changes) => {
      await t.clear(this.name)
      await t.ixClear(this.name)
      changes.push({ op: 'truncate', coll: this.name })
    })
  }

  /** drop removes the documents, the indexes and the counters of the collection. */
  async drop(): Promise<void> {
    await this.write(async (t, changes) => {
      await t.clear(this.name)
      await t.ixClear(this.name)
      await t.setMeta('ix:' + this.name, null)
      await t.setMeta('seq:' + this.name, null)
      changes.push({ op: 'truncate', coll: this.name })
    })
    this.prepared = null
  }

  /** watch calls fn on each change of the collection that matches filter (null: all). */
  watch(filter: Doc | null, fn: (change: Change) => void): () => void {
    const q = filter ? parseWhere(filter, this.queryOptions()) : null

    return this.db.listen(this.name, (c) => {
      if (!q || c.op === 'truncate') {
        fn(c)

        return
      }

      if (c.doc) {
        if (q.match(c.doc)) {
          fn(c)
        }

        return
      }

      // A big document from another tab comes with no doc. A delete can not be read
      // any more, so it goes to the watcher; an insert or update is read from the store.
      if (c.op === 'delete') {
        fn(c)

        return
      }

      void this.get(c._id!).then(
        (doc) => {
          if (doc && q.match(doc)) {
            fn({ ...c, doc })
          }
        },
        () => undefined,
      )
    })
  }


  /** sweep deletes the documents that are expired or past the retention. It gives their number. */
  async sweep(): Promise<number> {
    const hidden = this.hidden(this.now())

    if (hidden.length === 0) {
      return 0
    }

    await this.prepare()

    const q = parseWhere(hidden.length === 1 ? hidden[0]! : { $or: hidden }, this.queryOptions())

    return this.write(async (t, changes) => {
      const recs = (await t.all(this.name)).filter((r) => q.match(r.doc))

      for (const rec of recs) {
        await this.remove(t, rec)
        changes.push({ op: 'delete', coll: this.name, _id: rec.id, _v: rec.v, doc: withVersion(rec) })
      }

      return recs.length
    })
  }

  expires(): boolean {
    return !!this.def.expiresField || (!!this.def.time && (!!this.def.ttl || !!this.def.retention))
  }

  // The parts.

  private now(): number {
    return this.db.now()
  }

  private queryOptions(): QueryOptions {
    return { timeField: this.def.time, expiresField: this.def.expiresField, now: () => this.now() }
  }

  private isTime = (path: string): boolean => path === this.def.time || (!!this.def.expiresField && path === this.def.expiresField)

  private indexFields(): string[] {
    const all = [...(this.def.indexes ?? []), ...(this.def.unique ?? [])].filter((f) => f !== '_id')

    return [...new Set(all)]
  }

  /** hidden are the where clauses of the documents a read must not see. */
  private hidden(now: number): Doc[] {
    const out: Doc[] = []
    const { time, ttl, retention, expiresField } = this.def

    if (time && ttl) {
      out.push(expiredWhere(time, now - parseDuration(ttl)))
    }

    if (expiresField) {
      out.push(expiredWhere(expiresField, now))
    }

    if (time && retention) {
      out.push(expiredWhere(time, now - parseDuration(retention)))
    }

    return out
  }

  private hide(q: Query): void {
    for (const w of this.hidden(q.clock())) {
      q.hide(w)
    }
  }

  private visible(doc: Doc): boolean {
    const hidden = this.hidden(this.now())

    if (hidden.length === 0) {
      return true
    }

    const q = parseWhere({}, this.queryOptions())

    for (const w of hidden) {
      q.hide(w)
    }

    return q.match(doc)
  }

  private expiresAt(expireIn: number | string | undefined): string | undefined {
    if (expireIn === undefined) {
      return undefined
    }

    if (!this.def.expiresField) {
      throw new NdbError('ttl_not_enabled', 'expireIn needs expiresField in the definition of ' + this.name)
    }

    return formatTime(instantOf(this.now() + parseDuration(expireIn)))
  }

  private checkDoc(input: unknown): Doc {
    if (!isObject(input)) {
      throw new NdbError('invalid_doc', 'a document must be an object')
    }

    checkDollarKeys(input)

    const doc = structuredCopy(input)

    delete doc._v

    if (!('_id' in doc)) {
      doc._id = this.db.newID()
    } else if (typeof doc._id !== 'string' || doc._id === '') {
      throw new NdbError('invalid_id', 'field "_id" must be a non-empty string')
    }

    return doc
  }

  private guardQuery(guard: Doc): Query {
    checkFilter(guard)

    if ('_id' in guard) {
      throw new NdbError('invalid_query', 'the guard must not name _id')
    }

    return parseWhere(guard, this.queryOptions())
  }

  private filterQuery(query: Doc, many: boolean): Query {
    if (!isObject(query) || Object.keys(query).length === 0) {
      throw new NdbError('empty_filter', 'the query must not be empty')
    }

    checkFilter(query)

    const q = parseWhere(query, this.queryOptions())
    const indexed = ['_id', ...this.indexFields().map((f) => f.split(',')[0]!)]

    if (many && !q.indexable().some((c) => indexed.includes(c.path))) {
      throw new NdbError('unindexed_many', 'many needs _id or an indexed field in the query')
    }

    this.hide(q)

    return q
  }

  /** matches are the documents of q in insertion order; without many, the first. */
  private async matches(t: StoreTx, q: Query, many: boolean): Promise<Rec[]> {
    const hits = (await this.candidates(t, q)).filter((r) => q.match(r.doc)).sort((a, b) => a.seq - b.seq)

    return many ? hits : hits.slice(0, 1)
  }

  private async create(t: StoreTx, changes: Change[], base: Doc, ops: ReturnType<typeof compileOps>, expires: string | undefined): Promise<UpdateResult> {
    const doc = this.checkDoc(base)

    applyOps(doc, ops, true)

    if (expires !== undefined) {
      doc[this.def.expiresField!] = expires
    }

    const old = await t.get(this.name, doc._id as string)
    const rec = await this.save(t, old, doc)
    const out = withVersion(rec)

    changes.push({ op: old ? 'update' : 'insert', coll: this.name, _id: rec.id, _v: rec.v, doc: out })

    return { matched: 0, modified: 1, doc: out }
  }

  private async change(t: StoreTx, changes: Change[], old: Rec, ops: ReturnType<typeof compileOps>, expires: string | undefined): Promise<UpdateResult> {
    const doc = structuredCopy(old.doc)
    let changed = applyOps(doc, ops)

    if (expires !== undefined && doc[this.def.expiresField!] !== expires) {
      doc[this.def.expiresField!] = expires
      changed = true
    }

    if (!changed) {
      return { matched: 1, modified: 0, doc: withVersion(old) }
    }

    const rec = await this.save(t, old, doc)
    const out = withVersion(rec)

    changes.push({ op: 'update', coll: this.name, _id: rec.id, _v: rec.v, doc: out })

    return { matched: 1, modified: 1, doc: out }
  }

  /** save writes doc over old (or as new): unique keys, index keys, version, position. */
  private async save(t: StoreTx, old: Rec | undefined, doc: Doc): Promise<Rec> {
    const id = doc._id as string

    for (const field of this.def.unique ?? []) {
      for (const key of uniqueKeys(doc, field, this.isTime)) {
        const owners = (await t.ixRange(this.name, field, key, key + '\x00')).filter((o) => o !== id)

        if (owners.length > 0) {
          throw new NdbError('unique_violation', field + '=' + showKey(doc, field, this.isTime) + ' is used by ' + owners[0])
        }
      }
    }

    for (const field of this.indexFields()) {
      if (old) {
        for (const key of docKeys(old.doc, field, this.isTime)) {
          await t.ixRemove(this.name, field, key, id)
        }
      }

      for (const key of docKeys(doc, field, this.isTime)) {
        await t.ixAdd(this.name, field, key, id)
      }
    }

    const seq = old?.seq ?? (await this.nextSeq(t))

    const rec: Rec = { id, seq, v: (old?.v ?? 0) + 1, doc }

    await t.put(this.name, rec)

    return rec
  }

  /** write runs fn in a write transaction and keeps the insertion counter at its end. */
  private write<T>(fn: (t: StoreTx, changes: Change[]) => Promise<T>): Promise<T> {
    return this.db.write(async (t, changes) => {
      const out = await fn(t, changes)
      const last = this.seqs.get(t)

      if (last !== undefined) {
        await t.setMeta('seq:' + this.name, last)
      }

      return out
    })
  }

  /** nextSeq is the next insertion position: the counter is read once per transaction. */
  private async nextSeq(t: StoreTx): Promise<number> {
    const last = this.seqs.get(t) ?? (((await t.getMeta('seq:' + this.name)) as number | undefined) ?? 0)

    this.seqs.set(t, last + 1)

    return last + 1
  }

  private async remove(t: StoreTx, rec: Rec): Promise<void> {
    for (const field of this.indexFields()) {
      for (const key of docKeys(rec.doc, field, this.isTime)) {
        await t.ixRemove(this.name, field, key, rec.id)
      }
    }

    await t.delete(this.name, rec.id)
  }

  /**
   * candidates plans the read: ids by _id, keys of an index for an
   * equality, a range of an index for numbers and times, else every
   * document. The caller still matches each one.
   */
  private async candidates(t: StoreTx, q: Query): Promise<Rec[]> {
    const ids = await this.plan(t, q)

    if (ids === null) {
      return t.all(this.name)
    }

    const out: Rec[] = []

    for (const id of new Set(ids)) {
      const rec = await t.get(this.name, id)

      if (rec) {
        out.push(rec)
      }
    }

    return out
  }

  private async plan(t: StoreTx, q: Query): Promise<string[] | null> {
    const conds = q.indexable()
    const point = (path: string) => conds.find((c) => c.path === path && (c.op === 'eq' || c.op === 'in'))
    const byID = point('_id')

    if (byID) {
      return byID.vals.filter((v) => typeof v.raw === 'string').map((v) => v.raw as string)
    }

    const fields = this.indexFields()

    for (const field of fields) {
      const first = field.split(',')[0]!
      const c = point(first)

      if (!c) {
        continue
      }

      const ids: string[] = []

      for (const v of c.vals) {
        const key = encodeKey(v)!

        if (field.includes(',')) {
          ids.push(...(await t.ixRange(this.name, field, key + SEP, key + '\x02')))
        } else {
          ids.push(...(await t.ixRange(this.name, field, key, key + '\x00')))
        }
      }

      return ids
    }

    for (const field of fields.filter((f) => !f.includes(','))) {
      const range = conds.filter((c) => c.path === field && c.op !== 'eq' && c.op !== 'in')

      if (range.length === 0 || !range.every((c) => rangeable(c.vals[0]!)) || new Set(range.map((c) => c.vals[0]!.k)).size !== 1) {
        continue
      }

      const kind = encodeKey(range[0]!.vals[0]!)![0]!
      let lo = kind
      let hi = String.fromCharCode(kind.charCodeAt(0) + 1)

      for (const c of range) {
        const key = encodeKey(c.vals[0]!)!

        if ((c.op === 'gt' || c.op === 'gte') && key > lo) {
          lo = key
        }

        if ((c.op === 'lt' || c.op === 'lte') && key + '\x00' < hi) {
          hi = key + '\x00'
        }
      }

      return t.ixRange(this.name, field, lo, hi)
    }

    return null
  }

  /** prepare builds the indexes of the definition once, and drops the old ones. */
  prepare(): Promise<void> {
    this.prepared ??= this.syncIndexes().catch((err) => {
      this.prepared = null

      throw err
    })

    return this.prepared
  }

  private async syncIndexes(): Promise<void> {
    const want = { fields: this.indexFields(), time: this.def.time ?? '', expires: this.def.expiresField ?? '' }

    await this.write(async (t) => {
      const have = (await t.getMeta('ix:' + this.name)) as typeof want | null | undefined
      const sameTime = have && have.time === want.time && have.expires === want.expires
      const built = sameTime ? have.fields : []

      for (const field of have?.fields ?? []) {
        if (!want.fields.includes(field) || !sameTime) {
          await t.ixClear(this.name, field)
        }
      }

      const missing = want.fields.filter((f) => !built.includes(f))

      if (missing.length > 0) {
        for (const rec of await t.all(this.name)) {
          for (const field of missing) {
            for (const key of docKeys(rec.doc, field, this.isTime)) {
              await t.ixAdd(this.name, field, key, rec.id)
            }
          }
        }
      }

      if (!have || JSON.stringify(have) !== JSON.stringify(want)) {
        await t.setMeta('ix:' + this.name, want)
      }
    })

    if (this.expires()) {
      this.db.sweepLater(this)
    }
  }
}

/** withVersion is the document with "_v" first. */
function withVersion(rec: Rec): Doc {
  const doc = { ...rec.doc }

  delete doc._v

  return { _v: rec.v, ...doc }
}

/** perRows keeps the first per.limit rows of each value of per.field. */
function perRows(q: Query, hits: Hit[]): Hit[] {
  const per = q.per!
  const counts = new Map<string, number>()

  return hits.filter((h) => {
    let keep = false

    for (const v of elements(h.rec.doc, per.field, q.isTime(per.field))) {
      const key = perKey(v)
      const n = counts.get(key) ?? 0

      if (n < per.limit) {
        counts.set(key, n + 1)
        keep = true
      }
    }

    return keep
  })
}

/** equalities are the plain fields of a filter: the document an upsert makes. */
function equalities(query: Doc): Doc {
  const doc: Doc = {}

  for (const [k, v] of Object.entries(query)) {
    if (k.startsWith('$') || (isObject(v) && Object.keys(v).some((x) => x.startsWith('$')))) {
      continue
    }

    setPath(doc, k, structuredCopy(v))
  }

  return doc
}

function showKey(doc: Doc, field: string, isTime: (p: string) => boolean): string {
  return field
    .split(',')
    .map((p) => elements(doc, p, isTime(p)).map((v) => (typeof v.raw === 'string' ? v.raw : JSON.stringify(v.raw)))[0] ?? '')
    .join(',')
}

export { WRITE_OPS }
