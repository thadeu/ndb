/**
 * The query language of a search, as in the daemon (internal/query): parse,
 * match, sort, cursors. It has no storage: the collection gives it the
 * documents.
 *
 * Matching rules: missing is not null; $ne and $nin also match a missing
 * field; $gt and the other ranges compare values of one type only; an
 * array field matches when any element matches (or the whole array).
 */

import { isDateMath, resolveDateMath } from './datemath.js'
import { base64url, fromBase64url, hash64 } from './encoding.js'
import { NdbError, invalid } from './errors.js'
import { compileRegex } from './regex.js'
import { type Doc, Kind, MISSING, type Value, canon, compare, compareText, formatTime, fromJSON, isObject, isScalar, timeValue } from './value.js'

export interface QueryOptions {
  // The time field of the collection: RFC 3339 strings compare as time.
  timeField?: string

  // The TTL field of the collection; its strings compare as time too.
  expiresField?: string

  // The clock of date math, in ms; Date.now by default.
  now?: () => number
}

export interface SortKey {
  path: string
  desc: boolean
}

export interface Per {
  field: string
  limit: number
}

/** Cond is one condition that an index can answer (top level, AND). */
export interface Cond {
  path: string
  op: 'eq' | 'in' | 'gt' | 'gte' | 'lt' | 'lte'
  vals: Value[]
}

/** Pos is the place of a row in the result order. */
export interface Pos {
  keys: Value[] | null
  id: string
  seq: number
}

type Node = (m: Doc) => boolean

interface Op {
  name: string
  vals: Value[]
  flag?: boolean
  sub?: Op[]
  re?: RegExp
}

export const ID = '_id'

const TOP_KEYS = ['query', 'fields', 'sort', 'limit', 'skip', 'after', 'count', 'snapshot', 'explain', 'versions', 'per']

export class Query {
  fields: string[] | null = null
  sort: SortKey[] = []
  limit = 0
  skip = 0
  after = ''
  count = false
  versions = false
  per: Per | null = null

  readonly opts: QueryOptions
  where: Node = () => true
  raw: unknown = undefined

  // user is the where of the request, before hide added the rows a read
  // can not see.
  private user: Node | null = null
  private userConds: Cond[] | null = null
  conds: Cond[] = []
  private nowMs = 0
  private parent: Query | null = null

  constructor(opts: QueryOptions = {}, parent: Query | null = null) {
    this.opts = opts
    this.parent = parent
  }

  isTime(path: string): boolean {
    return path === this.opts.timeField || (!!this.opts.expiresField && path === this.opts.expiresField)
  }

  match(m: Doc): boolean {
    return this.where(m)
  }

  /** indexable lists the conditions of the request that an index can answer. */
  indexable(): Cond[] {
    return this.userConds ?? this.conds
  }

  /** clock is the instant of every date math of the query, read once. */
  clock(): number {
    if (this.parent) {
      return this.parent.clock()
    }

    if (this.nowMs === 0) {
      this.nowMs = this.opts.now ? this.opts.now() : Date.now()
    }

    return this.nowMs
  }

  setClock(ms: number): void {
    this.nowMs = ms
  }

  /** hide removes from the result every row that where matches. */
  hide(where: Doc): void {
    if (!this.user) {
      this.user = this.where
      this.userConds = this.conds
    }

    const user = this.where
    const hidden = this.compileWhere(where, [])

    this.where = (m) => user(m) && !hidden(m)
  }

  compileWhere(m: Doc, conds: Cond[] | null): Node {
    const nodes: Node[] = []

    for (const k of Object.keys(m).sort(compareText)) {
      const v = m[k]

      if (k === '$and' || k === '$or' || k === '$nor') {
        nodes.push(this.compileList(k, v))
      } else if (k === '$not') {
        if (!isObject(v)) {
          throw invalid('$not must be an object')
        }

        const inner = this.compileWhere(v, null)

        nodes.push((d) => !inner(d))
      } else if (k.startsWith('$')) {
        throw invalid(`unknown operator ${k}`)
      } else {
        nodes.push(this.compileField(k, v, conds))
      }
    }

    return (d) => nodes.every((n) => n(d))
  }

  private compileList(name: string, v: unknown): Node {
    if (!Array.isArray(v) || v.length === 0 || !v.every(isObject)) {
      throw invalid(`${name} must be a non-empty array of objects`)
    }

    const nodes = v.map((e) => this.compileWhere(e as Doc, null))

    if (name === '$or') {
      return (d) => nodes.some((n) => n(d))
    }

    if (name === '$nor') {
      return (d) => !nodes.some((n) => n(d))
    }

    return (d) => nodes.every((n) => n(d))
  }

  private compileField(path: string, v: unknown, conds: Cond[] | null): Node {
    checkPath(path)

    const parts = path.split('.')
    const isTime = this.isTime(path)
    const obj = isObject(v) ? v : null
    const opKeys = obj ? Object.keys(obj).filter((k) => k.startsWith('$')).length : 0

    if (obj && opKeys > 0 && opKeys < Object.keys(obj).length) {
      throw invalid(`${path} mixes operators and plain keys`)
    }

    if (obj && '$elemMatch' in obj) {
      return this.compileElemMatch(path, parts, isTime, obj)
    }

    let ops: Op[]

    if (!obj || opKeys === 0) {
      ops = [{ name: 'eq', vals: [this.value(v, isTime)] }]
    } else {
      ops = this.compileOps(obj, isTime)
    }

    if (path === ID) {
      for (const o of ops) {
        o.vals = o.vals.map(textID)
      }
    }

    if (conds) {
      for (const o of ops) {
        if (['eq', 'in', 'gt', 'gte', 'lt', 'lte'].includes(o.name) && o.vals.every(isScalar)) {
          conds.push({ path, op: o.name as Cond['op'], vals: o.vals })
        }
      }
    }

    return (d) => {
      const leaves: unknown[] = []
      const found = resolve(d, parts, leaves)
      let cands = candidates(leaves, isTime)

      if (path === ID) {
        cands = cands.map(textID)
      }

      return matchAll(ops, cands, found)
    }
  }

  private compileOps(m: Doc, isTime: boolean): Op[] {
    if ('$options' in m && !('$regex' in m)) {
      throw invalid('$options needs $regex')
    }

    const ops: Op[] = []

    for (const k of Object.keys(m).sort(compareText)) {
      if (k === '$options') {
        continue
      }

      if (k === '$regex') {
        ops.push(compileRegexOp(m))

        continue
      }

      ops.push(this.compileOp(k, m[k], isTime))
    }

    return ops
  }

  private compileOp(key: string, v: unknown, isTime: boolean): Op {
    const name = key.slice(1)

    switch (name) {
      case 'eq':
      case 'ne':
        return { name, vals: [this.value(v, isTime)] }
      case 'gt':
      case 'gte':
      case 'lt':
      case 'lte': {
        const val = this.value(v, isTime)

        if (!isScalar(val)) {
          throw invalid(`${key} needs a scalar operand`)
        }

        return { name, vals: [val] }
      }
      case 'in':
      case 'nin':
        if (!Array.isArray(v)) {
          throw invalid(`${key} needs an array`)
        }

        return { name, vals: v.map((e) => this.value(e, isTime)) }
      case 'exists':
        if (typeof v !== 'boolean') {
          throw invalid('$exists needs a boolean')
        }

        return { name, vals: [], flag: v }
      case 'not': {
        if (!isObject(v) || Object.keys(v).length === 0 || !Object.keys(v).every((k) => k.startsWith('$'))) {
          throw invalid('$not needs an operator object')
        }

        return { name, vals: [], sub: this.compileOps(v, isTime) }
      }
      case 'elemMatch':
        throw invalid('$elemMatch must be the only operator of its field')
    }

    throw invalid(`unknown operator ${key}`)
  }

  private compileElemMatch(path: string, parts: string[], isTime: boolean, m: Doc): Node {
    if (Object.keys(m).length !== 1) {
      throw invalid(`$elemMatch must be the only operator of ${path}`)
    }

    const inner = m.$elemMatch

    if (!isObject(inner) || Object.keys(inner).length === 0) {
      throw invalid('$elemMatch needs a non-empty object')
    }

    const keys = Object.keys(inner)
    const logical = keys.some((k) => k === '$and' || k === '$or' || k === '$nor')
    let test: (el: unknown) => boolean

    if (keys.every((k) => k.startsWith('$')) && !logical) {
      const ops = this.compileOps(inner, isTime)

      test = (el) => matchAll(ops, candidates([el], isTime), true)
    } else {
      const sub = new Query({ now: this.opts.now }, this)
      const node = sub.compileWhere(inner, null)

      test = (el) => isObject(el) && node(el)
    }

    return (d) => {
      const leaves: unknown[] = []

      resolve(d, parts, leaves)

      return leaves.some((l) => Array.isArray(l) && l.some(test))
    }
  }

  /** value is the Value of an operand; "now..." on the time field is date math. */
  private value(v: unknown, isTime: boolean): Value {
    if (typeof v !== 'string' || !isTime || !isDateMath(v)) {
      return fromJSON(v, isTime)
    }

    return timeValue(resolveDateMath(v, this.clock()))
  }

  // Sort and pages.

  sortKeys(m: Doc): Value[] | null {
    if (this.sort.length === 0) {
      return null
    }

    return this.sort.map((s) => pick(elements(m, s.path, this.isTime(s.path)), s.desc))
  }

  cmp(a: Pos, b: Pos): number {
    if (this.sort.length === 0) {
      return a.seq - b.seq
    }

    for (let i = 0; i < this.sort.length; i++) {
      const c = compare(a.keys![i]!, b.keys![i]!)

      if (c !== 0) {
        return this.sort[i]!.desc ? -c : c
      }
    }

    const c = compareText(a.id, b.id)

    return this.sort[this.sort.length - 1]!.desc ? -c : c
  }

  /** hash binds a cursor to the where and the sort of the query. */
  hash(): string {
    let s = canon(this.raw ?? null)

    for (const k of this.sort) {
      s += '|' + k.path + (k.desc ? '-' : '')
    }

    return hash64(s)
  }

  encodeCursor(p: Pos): string {
    const keys = (p.keys ?? []).map((k) => (k.k === Kind.Missing ? [0] : [1, k.k === Kind.Time ? formatTime({ sec: k.sec!, ns: k.ns! }) : k.raw]))
    const c: Record<string, unknown> = { s: keys, i: p.id, p: p.seq, h: this.hash() }

    if (this.nowMs !== 0) {
      c.t = this.nowMs
    }

    return base64url(JSON.stringify(c))
  }

  decodeCursor(tok: string): Pos {
    const text = fromBase64url(tok)
    let c: { s?: unknown[][]; i?: string; p?: number; h?: string } | null

    try {
      c = text === null ? null : JSON.parse(text)
    } catch {
      c = null
    }

    if (!isObject(c)) {
      throw new NdbError('cursor_invalid', 'bad cursor')
    }

    const keys = Array.isArray(c.s) ? c.s : []

    if (c.h !== this.hash() || keys.length !== this.sort.length) {
      throw new NdbError('cursor_mismatch', 'the cursor was made for a different where, sort or collection pattern')
    }

    return {
      keys: this.sort.length === 0 ? null : keys.map((k, i) => (Array.isArray(k) && k.length === 2 ? sortValue(fromJSON(k[1], this.isTime(this.sort[i]!.path)), this.sort[i]!.path) : MISSING)),
      id: typeof c.i === 'string' ? c.i : '',
      seq: typeof c.p === 'number' ? c.p : 0,
    }
  }
}

/** parseQuery validates a search body. An empty body is an empty query. */
export function parseQuery(body: unknown, opts: QueryOptions = {}): Query {
  const q = new Query(opts)

  if (body === undefined || body === null) {
    return q
  }

  if (!isObject(body)) {
    throw invalid('body is not a JSON object')
  }

  for (const k of Object.keys(body)) {
    if (!TOP_KEYS.includes(k)) {
      throw invalid(`unknown key "${k}"`)
    }
  }

  if (typeof body.after === 'string') {
    const t = cursorNow(body.after)

    if (t) {
      q.setClock(t)
    }
  }

  if (body.query !== undefined) {
    if (!isObject(body.query)) {
      throw invalid('query must be an object')
    }

    const conds: Cond[] = []

    q.where = q.compileWhere(body.query, conds)
    q.conds = conds
    q.raw = body.query
  }

  if (body.sort !== undefined) {
    if (!isObject(body.sort)) {
      throw invalid('sort must be an object')
    }

    for (const [path, dir] of Object.entries(body.sort)) {
      checkPath(path)

      if (dir !== 1 && dir !== -1) {
        throw invalid(`sort "${path}" must be 1 or -1`)
      }

      q.sort.push({ path, desc: dir === -1 })
    }
  }

  for (const key of ['limit', 'skip'] as const) {
    const v = body[key]

    if (v === undefined) {
      continue
    }

    if (typeof v !== 'number' || !Number.isInteger(v) || v < 0) {
      throw invalid(`${key} must be a non-negative integer`)
    }

    q[key] = v
  }

  for (const key of ['count', 'snapshot', 'explain', 'versions'] as const) {
    const v = body[key]

    if (v !== undefined && typeof v !== 'boolean') {
      throw invalid(`${key} must be a boolean`)
    }
  }

  q.count = body.count === true
  q.versions = body.versions === true

  if (body.after !== undefined) {
    if (typeof body.after !== 'string') {
      throw invalid('after must be a string')
    }

    q.after = body.after
  }

  if (body.per !== undefined) {
    const p = body.per as Per

    if (!isObject(p) || typeof p.field !== 'string' || p.field === '' || typeof p.limit !== 'number' || !Number.isInteger(p.limit) || p.limit < 1) {
      throw invalid('per must be {"field": "<path>", "limit": <n ≥ 1>}')
    }

    checkPath(p.field)

    if (q.limit > 0 || q.skip > 0 || q.after !== '' || body.snapshot === true) {
      throw invalid('per does not go with limit, skip, after or snapshot: it gives the first per.limit rows of each value')
    }

    q.per = { field: p.field, limit: p.limit }
  }

  if (body.fields !== undefined) {
    if (!Array.isArray(body.fields) || !body.fields.every((f) => typeof f === 'string')) {
      throw invalid('fields must be an array of strings')
    }

    body.fields.forEach(checkPath)
    q.fields = body.fields as string[]
  }

  return q
}

/** parseWhere compiles a where object, for the filters of update and delete. */
export function parseWhere(where: Doc, opts: QueryOptions = {}): Query {
  const q = new Query(opts)
  const conds: Cond[] = []

  q.where = q.compileWhere(where, conds)
  q.conds = conds
  q.raw = where

  return q
}

function cursorNow(tok: string): number {
  const text = fromBase64url(tok)

  try {
    const c = text === null ? null : JSON.parse(text)

    return isObject(c) && typeof c.t === 'number' ? c.t : 0
  } catch {
    return 0
  }
}

export function checkPath(p: string): void {
  if (p === '' || p.split('.').includes('')) {
    throw invalid(`bad field path "${p}"`)
  }
}

function compileRegexOp(m: Doc): Op {
  if (typeof m.$regex !== 'string') {
    throw invalid('$regex needs a string pattern')
  }

  let options = ''

  if ('$options' in m) {
    if (typeof m.$options !== 'string') {
      throw invalid('$options needs a string')
    }

    options = m.$options
  }

  return { name: 'regex', vals: [], re: compileRegex(m.$regex, options) }
}

/** textID makes an _id value text: an id that looks like a time is still found by its text. */
function textID(v: Value): Value {
  return v.k === Kind.Time && typeof v.raw === 'string' ? { k: Kind.String, s: v.raw, raw: v.raw } : v
}

function sortValue(v: Value, path: string): Value {
  return path === ID ? textID(v) : v
}

function matchAll(ops: Op[], cands: Value[], found: boolean): boolean {
  return ops.every((o) => matchOp(o, cands, found))
}

function matchOp(o: Op, cands: Value[], found: boolean): boolean {
  switch (o.name) {
    case 'eq':
      return anyEq(cands, o.vals[0]!)
    case 'ne':
      return !anyEq(cands, o.vals[0]!)
    case 'in':
      return o.vals.some((v) => anyEq(cands, v))
    case 'nin':
      return !o.vals.some((v) => anyEq(cands, v))
    case 'exists':
      return found === o.flag
    case 'not':
      return !matchAll(o.sub!, cands, found)
    case 'regex':
      return cands.some((c) => (c.k === Kind.String && o.re!.test(c.s!)) || (c.k === Kind.Time && typeof c.raw === 'string' && o.re!.test(c.raw)))
  }

  const v = o.vals[0]!

  return cands.some((c) => {
    if (c.k !== v.k) {
      return false
    }

    const d = compare(c, v)

    switch (o.name) {
      case 'gt':
        return d > 0
      case 'gte':
        return d >= 0
      case 'lt':
        return d < 0
    }

    return d <= 0
  })
}

function anyEq(cands: Value[], v: Value): boolean {
  return cands.some((c) => c.k === v.k && compare(c, v) === 0)
}

/** resolve collects the values at parts, through arrays of objects. */
export function resolve(cur: unknown, parts: string[], out: unknown[], from = 0): boolean {
  if (from === parts.length) {
    out.push(cur)

    return true
  }

  if (Array.isArray(cur)) {
    let found = false

    for (const el of cur) {
      if (resolve(el, parts, out, from)) {
        found = true
      }
    }

    return found
  }

  if (isObject(cur)) {
    const key = parts[from]!

    if (!Object.prototype.hasOwnProperty.call(cur, key)) {
      return false
    }

    return resolve(cur[key], parts, out, from + 1)
  }

  return false
}

/** candidates are the elements of the leaves plus every whole array. */
function candidates(leaves: unknown[], isTime: boolean): Value[] {
  const out = flat(leaves, isTime)

  for (const l of leaves) {
    if (Array.isArray(l)) {
      out.push(fromJSON(l, isTime))
    }
  }

  return out
}

function flat(leaves: unknown[], isTime: boolean): Value[] {
  const out: Value[] = []

  for (const l of leaves) {
    if (Array.isArray(l)) {
      for (const e of l) {
        out.push(fromJSON(e, isTime))
      }
    } else {
      out.push(fromJSON(l, isTime))
    }
  }

  return out
}

/** elements are the values of path for sort and indexes: one per array element. */
export function elements(m: Doc, path: string, isTime: boolean): Value[] {
  const leaves: unknown[] = []

  if (!resolve(m, path.split('.'), leaves)) {
    return []
  }

  const vals = flat(leaves, isTime)

  return path === ID ? vals.map(textID) : vals
}

/** pick is the smallest element (the largest when desc); none is missing. */
function pick(vals: Value[], desc: boolean): Value {
  let best = MISSING

  vals.forEach((v, i) => {
    const c = compare(v, best)

    if (i === 0 || ((c < 0) !== desc && c !== 0)) {
      best = v
    }
  })

  return best
}

/** expiredWhere is the where of the rows whose time at path is at or before cutoff. */
export function expiredWhere(path: string, cutoffMs: number): Doc {
  const sec = Math.floor(cutoffMs / 1000)
  const t = formatTime({ sec, ns: (cutoffMs - sec * 1000) * 1e6 })

  return { $or: [{ [path]: { $lte: t } }, { [path]: { $lte: sec } }] }
}

/** project keeps the listed dot paths of doc (through objects, not arrays). */
export function project(fields: string[] | null, doc: Doc): Doc {
  if (!fields || fields.length === 0) {
    return doc
  }

  const out: Doc = {}

  for (const f of fields) {
    copyPath(out, doc, f.split('.'))
  }

  return out
}

export function copyPath(dst: Doc, src: Doc, parts: string[]): void {
  const key = parts[0]!

  if (!Object.prototype.hasOwnProperty.call(src, key)) {
    return
  }

  const v = src[key]

  if (parts.length === 1) {
    dst[key] = v

    return
  }

  if (!isObject(v)) {
    return
  }

  let child = dst[key]

  if (!isObject(child)) {
    child = {}
    dst[key] = child
  }

  copyPath(child as Doc, v, parts.slice(1))
}

/** perKey is the per bucket of a value. */
export function perKey(v: Value): string {
  switch (v.k) {
    case Kind.Number:
      return 'n' + v.n
    case Kind.Time:
      return 't' + v.sec + '.' + v.ns
    case Kind.Bool:
      return 'b' + v.b
  }

  return String(v.k) + (v.s ?? '')
}
