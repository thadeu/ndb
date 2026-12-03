/**
 * The aggregate pipeline, as in the daemon (internal/agg). A pipeline has
 * one $group; before it only $match, one $sort and one $unwind; after it
 * $match (or $having), $sort, $limit, $skip and $project. A pipeline with no
 * $group is a find ($match, $sort, $skip, $limit, $project).
 *
 * Group keys: missing and null are one key; groups leave sorted by _id.
 * Accumulators: $count ({}), $sum, $avg, $min, $max, $first, $last,
 * $distinct (a count), $addToSet. $dateTrunc cuts a time to minute, hour,
 * day, week (Monday) or month, in a time zone.
 */

import { base64url, fromBase64url, hash64 } from './encoding.js'
import { NdbError } from './errors.js'
import { type Pos, type Query, type QueryOptions, copyPath, parseQuery } from './query.js'
import { type Doc, type Instant, Kind, MISSING, NULL, type Value, compare, formatTime, fromJSON, isObject, parseDay, parseTime } from './value.js'

const TOP_KEYS = ['pipeline', 'limit', 'skip', 'after', 'count', 'explain']

const STAGES = ['$match', '$unwind', '$group', '$sort', '$limit', '$skip', '$project', '$having']

const UNITS = ['minute', 'hour', 'day', 'week', 'month']

const ACCS = ['$count', '$sum', '$avg', '$min', '$max', '$first', '$last', '$distinct', '$addToSet']

function bad(message: string): NdbError {
  return new NdbError('invalid_pipeline', message)
}

/** parseFor parses a find body; a query error becomes invalid_pipeline. */
function parseFor(body: Doc, opts: QueryOptions): Query {
  try {
    return parseQuery(body, opts)
  } catch (err) {
    if (err instanceof NdbError && err.code === 'invalid_query') {
      throw bad(err.message.replace(/^invalid_query: /, ''))
    }

    throw err
  }
}

interface Paging {
  limit: number
  skip: number
  after: string
  count: boolean
}

function parsePaging(top: Doc): Paging {
  const out: Paging = { limit: 0, skip: 0, after: '', count: false }

  for (const key of ['limit', 'skip'] as const) {
    const v = top[key]

    if (v === undefined) {
      continue
    }

    if (typeof v !== 'number' || !Number.isInteger(v) || v < 0) {
      throw bad(key + ' must be a non-negative integer')
    }

    out[key] = v
  }

  for (const key of ['count', 'explain']) {
    if (top[key] !== undefined && typeof top[key] !== 'boolean') {
      throw bad(key + ' must be a boolean')
    }
  }

  out.count = top.count === true

  if (top.after !== undefined) {
    if (typeof top.after !== 'string') {
      throw bad('after must be a string')
    }

    out.after = top.after
  }

  return out
}

function stageOf(raw: unknown): [string, unknown] {
  if (!isObject(raw) || Object.keys(raw).length !== 1) {
    throw bad('a stage must be an object with one $stage key')
  }

  const name = Object.keys(raw)[0]!

  if (!STAGES.includes(name)) {
    throw bad('unknown stage ' + name)
  }

  return [name, raw[name]]
}

function readCursor(tok: string): Doc {
  const text = fromBase64url(tok)
  let c: unknown

  try {
    c = text === null ? null : JSON.parse(text)
  } catch {
    c = null
  }

  if (!isObject(c) || typeof c.n !== 'number' || c.n < 0) {
    throw new NdbError('cursor_invalid', 'bad cursor')
  }

  return c
}

// Expressions: a path, a constant, or a $dateTrunc of a path.

type Expr = { kind: 'path'; slot: number } | { kind: 'const'; v: Value } | { kind: 'trunc'; slot: number; unit: string; zone: string }

function pathOf(s: string): string {
  const path = s.slice(1)

  if (path === '' || path.split('.').includes('') || path.startsWith('$')) {
    throw new Error('bad field path "' + s + '"')
  }

  return path
}

function checkName(name: string): void {
  if (name === '' || name.startsWith('$') || name.includes('.')) {
    throw new Error('bad field name "' + name + '": it must be non-empty, with no \'$\' prefix and no \'.\'')
  }
}

interface Acc {
  name: string
  op: string
  arg: Expr | null
}

class Group {
  single = false
  keys: { name: string; expr: Expr }[] = []
  accs: Acc[] = []
  paths: string[] = []
  needPos = false

  slot(path: string): number {
    const i = this.paths.indexOf(path)

    if (i >= 0) {
      return i
    }

    this.paths.push(path)

    return this.paths.length - 1
  }

  compileExpr(v: unknown): Expr {
    if (typeof v === 'string') {
      if (!v.startsWith('$')) {
        return { kind: 'const', v: fromJSON(v) }
      }

      return { kind: 'path', slot: this.slot(pathOf(v)) }
    }

    if (v === null || typeof v === 'boolean' || typeof v === 'number') {
      return { kind: 'const', v: fromJSON(v) }
    }

    if (isObject(v) && '$dateTrunc' in v && Object.keys(v).length === 1) {
      return this.compileTrunc(v.$dateTrunc)
    }

    throw new Error('unsupported expression ' + JSON.stringify(v))
  }

  private compileTrunc(spec: unknown): Expr {
    if (!isObject(spec)) {
      throw new Error('$dateTrunc needs an object')
    }

    for (const k of Object.keys(spec)) {
      if (k !== 'date' && k !== 'unit' && k !== 'timezone') {
        throw new Error('$dateTrunc: unknown key "' + k + '"')
      }
    }

    if (typeof spec.date !== 'string' || !spec.date.startsWith('$')) {
      throw new Error('$dateTrunc: date must be a field path like "$ts"')
    }

    const slot = this.slot(pathOf(spec.date))

    if (typeof spec.unit !== 'string' || !UNITS.includes(spec.unit)) {
      throw new Error('$dateTrunc: unit must be one of ' + UNITS.join(', '))
    }

    let zone = 'UTC'

    if ('timezone' in spec) {
      if (typeof spec.timezone !== 'string' || spec.timezone === '' || spec.timezone === 'Local' || !validZone(spec.timezone)) {
        throw new Error('$dateTrunc: unknown timezone ' + JSON.stringify(spec.timezone))
      }

      zone = spec.timezone
    }

    return { kind: 'trunc', slot, unit: spec.unit, zone }
  }
}

function compileGroup(arg: unknown): Group {
  if (!isObject(arg)) {
    throw bad('$group must be an object')
  }

  if (!('_id' in arg)) {
    throw bad('$group needs an _id')
  }

  const g = new Group()
  const id = arg._id

  try {
    const names = isObject(id) ? Object.keys(id) : []

    if (isObject(id) && !(names.length === 1 && names[0]!.startsWith('$'))) {
      if (names.length === 0) {
        throw new Error('a composite key needs at least one field')
      }

      for (const name of names) {
        checkName(name)
        g.keys.push({ name, expr: g.compileExpr(id[name]) })
      }
    } else {
      g.single = true
      g.keys = [{ name: '', expr: g.compileExpr(id) }]
    }
  } catch (err) {
    throw bad('_id: ' + (err as Error).message)
  }

  for (const name of Object.keys(arg).filter((k) => k !== '_id').sort()) {
    try {
      checkName(name)
    } catch (err) {
      throw bad((err as Error).message)
    }

    const spec = arg[name]

    if (!isObject(spec) || Object.keys(spec).length !== 1) {
      throw bad('accumulator "' + name + '" must be an object with one operator')
    }

    const op = Object.keys(spec)[0]!

    if (!ACCS.includes(op)) {
      throw bad('accumulator "' + name + '": unknown operator ' + op)
    }

    let argExpr: Expr | null = null

    if (op === '$count') {
      if (!isObject(spec[op]) || Object.keys(spec[op] as Doc).length !== 0) {
        throw bad('accumulator "' + name + '": $count takes {}')
      }
    } else {
      try {
        argExpr = g.compileExpr(spec[op])
      } catch (err) {
        throw bad('accumulator "' + name + '": ' + (err as Error).message)
      }
    }

    g.needPos = g.needPos || op === '$first' || op === '$last'
    g.accs.push({ name, op, arg: argExpr })
  }

  return g
}

function evalExpr(e: Expr, vals: Value[]): Value {
  switch (e.kind) {
    case 'path':
      return vals[e.slot]!
    case 'const':
      return e.v
  }

  return truncate(vals[e.slot]!, e.unit, e.zone)
}

// Time zones and $dateTrunc.

const zoneFormats = new Map<string, Intl.DateTimeFormat>()

function zoneFormat(zone: string): Intl.DateTimeFormat {
  let f = zoneFormats.get(zone)

  if (!f) {
    f = new Intl.DateTimeFormat('en-US', {
      timeZone: zone,
      hourCycle: 'h23',
      year: 'numeric',
      month: 'numeric',
      day: 'numeric',
      hour: 'numeric',
      minute: 'numeric',
      second: 'numeric',
    })
    zoneFormats.set(zone, f)
  }

  return f
}

function validZone(zone: string): boolean {
  try {
    zoneFormat(zone)

    return true
  } catch {
    return false
  }
}

/** wall is the date and time on the clock of zone at the instant ms. */
function wall(ms: number, zone: string): number[] {
  const parts: Record<string, number> = {}

  for (const p of zoneFormat(zone).formatToParts(new Date(ms))) {
    if (p.type !== 'literal') {
      parts[p.type] = Number(p.value)
    }
  }

  return [parts.year!, parts.month! - 1, parts.day!, parts.hour!, parts.minute!, parts.second!]
}

function utc(w: number[]): number {
  return Date.UTC(w[0]!, w[1]!, w[2]!, w[3]!, w[4]!, w[5]!)
}

/** fromWall is the instant when the clock of zone shows the date and time w. */
function fromWall(w: number[], zone: string): number {
  const asUTC = utc(w)
  let guess = asUTC

  for (let i = 0; i < 2; i++) {
    guess = asUTC - (utc(wall(guess, zone)) - guess)
  }

  return guess
}

function truncate(v: Value, unit: string, zone: string): Value {
  let t: Instant | null = null

  if (v.k === Kind.Time) {
    t = { sec: v.sec!, ns: v.ns! }
  } else if (v.k === Kind.String) {
    t = parseTime(v.s!) ?? parseDay(v.s!)
  }

  if (!t) {
    return NULL
  }

  const w = wall(t.sec * 1000, zone)
  let cut: number[]

  switch (unit) {
    case 'minute':
      cut = [w[0]!, w[1]!, w[2]!, w[3]!, w[4]!, 0]
      break
    case 'hour':
      cut = [w[0]!, w[1]!, w[2]!, w[3]!, 0, 0]
      break
    case 'day':
      cut = [w[0]!, w[1]!, w[2]!, 0, 0, 0]
      break
    case 'week': {
      const day = new Date(Date.UTC(w[0]!, w[1]!, w[2]!)).getUTCDay()

      cut = [w[0]!, w[1]!, w[2]! - ((day + 6) % 7), 0, 0, 0]
      break
    }
    default:
      cut = [w[0]!, w[1]!, 1, 0, 0, 0]
  }

  const ms = zone === 'UTC' ? utc(cut) : fromWall(cut, zone)
  const year = new Date(ms).getUTCFullYear()

  if (year < 1678 || year > 2261) {
    return NULL
  }

  const out = { sec: ms / 1000, ns: 0 }

  return { k: Kind.Time, sec: out.sec, ns: 0, raw: formatTime(out) }
}

/** valueOf is the value of path in a document: an array when the path walks an array. */
export function valueOf(m: Doc, path: string, isTime: boolean): Value {
  const leaves: unknown[] = []
  const via = { v: false }

  if (!resolveVia(m, path.split('.'), 0, leaves, via)) {
    return MISSING
  }

  if (!via.v && leaves.length === 1 && !Array.isArray(leaves[0])) {
    return fromJSON(leaves[0], isTime)
  }

  const raws: unknown[] = []

  for (const l of leaves) {
    if (Array.isArray(l)) {
      raws.push(...l)
    } else {
      raws.push(l)
    }
  }

  return fromJSON(raws)
}

function resolveVia(cur: unknown, parts: string[], from: number, out: unknown[], via: { v: boolean }): boolean {
  if (from === parts.length) {
    out.push(cur)

    return true
  }

  if (Array.isArray(cur)) {
    via.v = true

    let found = false

    for (const el of cur) {
      if (resolveVia(el, parts, from, out, via)) {
        found = true
      }
    }

    return found
  }

  if (isObject(cur) && Object.prototype.hasOwnProperty.call(cur, parts[from]!)) {
    return resolveVia(cur[parts[from]!], parts, from + 1, out, via)
  }

  return false
}

/** outRaw is the JSON value of v in an output row: numbers, UTC times. */
function outRaw(v: Value): unknown {
  switch (v.k) {
    case Kind.Number:
      return v.n
    case Kind.String:
      return v.s
    case Kind.Bool:
      return v.b
    case Kind.Time:
      return formatTime({ sec: v.sec!, ns: v.ns! })
    case Kind.Object:
    case Kind.Array:
      return v.raw
  }

  return null
}

function keyOf(v: Value): string {
  switch (v.k) {
    case Kind.Number:
      return v.k + ':' + v.n
    case Kind.Time:
      return v.k + ':' + v.sec + '.' + v.ns
    case Kind.Bool:
      return v.k + ':' + v.b
  }

  return v.k + ':' + (v.s ?? '')
}

// The group table.

interface AccState {
  n: number
  sum: number
  has: boolean
  val: Value
  pos: Pos | null
  elem: number
  set: Map<string, Value> | null
}

interface Bucket {
  keys: Value[]
  accs: AccState[]
}

export class Table {
  private groups = new Map<string, Bucket>()

  constructor(private p: Pipeline) {}

  add(vals: Value[], pos: Pos, elem = 0): void {
    const g = this.p.group
    const keyVals = g.keys.map((k) => {
      const v = evalExpr(k.expr, vals)

      return v.k === Kind.Missing ? NULL : v
    })
    const key = keyVals.map(keyOf).join('\x00')
    let b = this.groups.get(key)

    if (!b) {
      b = { keys: keyVals, accs: g.accs.map(() => ({ n: 0, sum: 0, has: false, val: MISSING, pos: null, elem: 0, set: null })) }
      this.groups.set(key, b)
    }

    for (let i = 0; i < g.accs.length; i++) {
      const def = g.accs[i]!

      this.accumulate(def, b.accs[i]!, def.arg ? evalExpr(def.arg, vals) : MISSING, pos, elem)
    }
  }

  private accumulate(def: Acc, a: AccState, v: Value, pos: Pos, elem: number): void {
    switch (def.op) {
      case '$count':
        a.n++

        return
      case '$sum':
        if (v.k === Kind.Number) {
          a.sum += v.n!
        }

        return
      case '$avg':
        if (v.k === Kind.Number) {
          a.sum += v.n!
          a.n++
        }

        return
      case '$min':
      case '$max': {
        if (v.k <= Kind.Null) {
          return
        }

        const c = compare(v, a.val)

        if (!a.has || (def.op === '$min' && c < 0) || (def.op === '$max' && c > 0)) {
          a.val = v
          a.has = true
        }

        return
      }
      case '$first':
      case '$last': {
        if (a.has) {
          let c = this.p.query.cmp(pos, a.pos!)

          if (c === 0) {
            c = elem - a.elem
          }

          if ((def.op === '$first' && c >= 0) || (def.op === '$last' && c <= 0)) {
            return
          }
        }

        a.val = v
        a.pos = pos
        a.elem = elem
        a.has = true

        return
      }
    }

    if (v.k <= Kind.Null) {
      return
    }

    a.set ??= new Map()

    if (!a.set.has(keyOf(v))) {
      a.set.set(keyOf(v), v)
    }
  }

  rows(): Doc[] {
    const g = this.p.group
    const list = [...this.groups.values()].sort((a, b) => {
      for (let i = 0; i < a.keys.length; i++) {
        const c = compare(a.keys[i]!, b.keys[i]!)

        if (c !== 0) {
          return c
        }
      }

      return 0
    })

    return list.map((b) => {
      const row: Doc = {}

      if (g.single) {
        row._id = outRaw(b.keys[0]!)
      } else {
        const id: Doc = {}

        g.keys.forEach((k, i) => {
          id[k.name] = outRaw(b.keys[i]!)
        })
        row._id = id
      }

      g.accs.forEach((def, i) => {
        row[def.name] = result(def.op, b.accs[i]!)
      })

      return row
    })
  }
}

function result(op: string, a: AccState): unknown {
  switch (op) {
    case '$distinct':
      return a.set ? a.set.size : 0
    case '$addToSet':
      return [...(a.set?.values() ?? [])].sort(compare).map(outRaw)
    case '$count':
      return a.n
    case '$sum':
      return a.sum
    case '$avg':
      return a.n === 0 ? null : a.sum / a.n
  }

  return a.has ? outRaw(a.val) : null
}

// Stages after the group.

interface Stage {
  name: string
  q?: Query
  n?: number
  fields?: string[]
  drop?: boolean
  noID?: boolean
}

function compileStage(name: string, arg: unknown): Stage {
  switch (name) {
    case '$match':
    case '$having':
      return { name: '$match', q: parseStageQuery('$match', { query: arg }) }
    case '$sort':
      return { name, q: parseStageQuery(name, { sort: arg }) }
    case '$limit':
    case '$skip':
      if (typeof arg !== 'number' || !Number.isInteger(arg) || arg < 0 || (name === '$limit' && arg === 0)) {
        throw bad(name + ' must be a positive integer')
      }

      return { name, n: arg }
  }

  return compileProject(arg)
}

function parseStageQuery(name: string, body: Doc): Query {
  try {
    return parseQuery(body)
  } catch (err) {
    throw bad(name + ': ' + (err as Error).message.replace(/^invalid_query: /, ''))
  }
}

function compileProject(arg: unknown): Stage {
  if (!isObject(arg) || Object.keys(arg).length === 0) {
    throw bad('$project must be a non-empty object of field: 1 or 0')
  }

  const kept: string[] = []
  const removed: string[] = []

  for (const [name, v] of Object.entries(arg)) {
    const on = v === 1 || v === true ? true : v === 0 || v === false ? false : null

    if (on === null || name.split('.').includes('')) {
      throw bad('$project: "' + name + '" must be 1 or 0')
    }

    if (on) {
      kept.push(name)
    } else {
      removed.push(name)
    }
  }

  if (kept.length > 0 && removed.length > 0 && (removed.length > 1 || removed[0] !== '_id')) {
    throw bad('$project cannot mix kept and removed fields')
  }

  const drop = kept.length === 0

  return { name: '$project', fields: drop ? removed : kept, drop, noID: removed.includes('_id') }
}

function applyStage(st: Stage, rows: Doc[]): Doc[] {
  switch (st.name) {
    case '$match':
      return rows.filter((r) => st.q!.match(r))
    case '$sort': {
      const list = rows.map((row, i) => ({ row, i, pos: { keys: st.q!.sortKeys(row), id: '', seq: 0 } }))

      list.sort((a, b) => st.q!.cmp(a.pos, b.pos) || a.i - b.i)

      return list.map((k) => k.row)
    }
    case '$limit':
      return rows.slice(0, st.n)
    case '$skip':
      return rows.slice(st.n)
  }

  return rows.map((r) => projectRow(st, r))
}

function projectRow(st: Stage, r: Doc): Doc {
  if (st.drop) {
    let cp = r

    for (const f of st.fields!) {
      cp = dropPath(cp, f.split('.'))
    }

    return cp
  }

  const out: Doc = {}

  if (!st.noID) {
    out._id = r._id
  }

  for (const f of st.fields!) {
    copyPath(out, r, f.split('.'))
  }

  return out
}

function dropPath(m: Doc, parts: string[]): Doc {
  const key = parts[0]!

  if (!(key in m)) {
    return m
  }

  const out = { ...m }

  if (parts.length === 1) {
    delete out[key]

    return out
  }

  if (isObject(m[key])) {
    out[key] = dropPath(m[key] as Doc, parts.slice(1))
  }

  return out
}

// $unwind: one row per element of an array, before $group.

interface Unwind {
  path: string[]
  preserve: boolean
  index: string
  match: Query | null
}

function compileUnwind(arg: unknown): Unwind {
  let path: unknown = arg
  let preserve = false
  let index = ''

  if (typeof arg !== 'string') {
    if (!isObject(arg)) {
      throw bad('$unwind takes "$path" or {"path": "$path", ...}')
    }

    for (const k of Object.keys(arg)) {
      if (k !== 'path' && k !== 'preserveNullAndEmptyArrays' && k !== 'includeArrayIndex') {
        throw bad('$unwind: unknown key "' + k + '"')
      }
    }

    if (typeof arg.path !== 'string') {
      throw bad('$unwind needs "path": "$path"')
    }

    path = arg.path
    preserve = arg.preserveNullAndEmptyArrays === true
    index = typeof arg.includeArrayIndex === 'string' ? arg.includeArrayIndex : ''
  }

  const s = path as string

  if (!s.startsWith('$') || s.length === 1 || s.startsWith('$$')) {
    throw bad('$unwind: the path must be "$" and a field, such as "$items"')
  }

  if (index.startsWith('$') || index.includes('.') || index === '_id') {
    throw bad('$unwind: includeArrayIndex is the name of a top-level field, with no $, and not _id')
  }

  return { path: s.slice(1).split('.'), preserve, index, match: null }
}

function lookup(m: Doc, path: string[]): { ok: boolean; val: unknown } {
  let cur: unknown = m

  for (const k of path) {
    if (!isObject(cur) || !Object.prototype.hasOwnProperty.call(cur, k)) {
      return { ok: false, val: undefined }
    }

    cur = cur[k]
  }

  return { ok: true, val: cur }
}

function unwindCopy(m: Doc, path: string[]): [Doc, Doc] {
  const root = { ...m }
  let leaf = root

  for (const k of path.slice(0, -1)) {
    const next = { ...(leaf[k] as Doc) }

    leaf[k] = next
    leaf = next
  }

  return [root, leaf]
}

function withIndex(m: Doc, index: string, v: unknown): Doc {
  return index ? { ...m, [index]: v } : m
}

// The pipeline with a $group.

export class Pipeline {
  group!: Group
  query!: Query
  unwind: Unwind | null = null
  post: Stage[] = []
  paging!: Paging
  hash = ''
  private timeField = ''

  table(): Table {
    return new Table(this)
  }

  values(m: Doc): Value[] {
    return this.group.paths.map((p) => valueOf(m, p, p === this.timeField))
  }

  /** expand calls add with the values of each row that $unwind makes of m. */
  expand(m: Doc, add: (vals: Value[], elem: number) => void): void {
    const u = this.unwind!
    const { ok, val } = lookup(m, u.path)
    const last = u.path[u.path.length - 1]!
    const emit = (row: Doc, elem: number) => {
      if (!u.match || u.match.match(row)) {
        add(this.values(row), elem)
      }
    }

    if (!ok || val === null || (Array.isArray(val) && val.length === 0)) {
      if (!u.preserve) {
        return
      }

      let row = m

      if (Array.isArray(val)) {
        const [root, leaf] = unwindCopy(m, u.path)

        delete leaf[last]
        row = root
      }

      emit(withIndex(row, u.index, null), 0)

      return
    }

    if (!Array.isArray(val)) {
      emit(withIndex(m, u.index, null), 0)

      return
    }

    const [row, leaf] = unwindCopy(m, u.path)

    val.forEach((el, i) => {
      leaf[last] = el

      if (u.index) {
        row[u.index] = i
      }

      emit(row, i)
    })
  }

  static parse(top: Doc, opts: QueryOptions): Pipeline {
    const p = new Pipeline()

    p.timeField = opts.timeField ?? ''

    for (const k of Object.keys(top)) {
      if (!TOP_KEYS.includes(k)) {
        throw bad('unknown key "' + k + '"')
      }
    }

    if (!('pipeline' in top)) {
      throw bad('pipeline is required')
    }

    const stages = top.pipeline

    if (!Array.isArray(stages) || stages.length === 0) {
      throw bad('pipeline must be a non-empty array of stages')
    }

    p.hash = hash64(JSON.stringify(stages))
    p.paging = parsePaging(top)

    const matches: unknown[] = []
    const elems: unknown[] = []
    let sortArg: unknown

    for (const raw of stages) {
      const [name, arg] = stageOf(raw)
      const grouped = p.group !== undefined

      if (name === '$unwind') {
        if (grouped) {
          throw bad('$unwind after $group is not supported: put it before')
        }

        if (p.unwind) {
          throw bad('only one $unwind stage is allowed')
        }

        p.unwind = compileUnwind(arg)
      } else if (name === '$match' && p.unwind && !grouped) {
        elems.push(arg)
      } else if (name === '$group') {
        if (grouped) {
          throw bad('only one $group stage is allowed')
        }

        p.group = compileGroup(arg)
      } else if (!grouped) {
        sortArg = beforeGroup(name, arg, matches, sortArg)
      } else {
        p.post.push(compileStage(name, arg))
      }
    }

    if (!p.group) {
      throw bad('the pipeline needs a $group stage')
    }

    const body: Doc = {}

    if (matches.length === 1) {
      body.query = matches[0]
    } else if (matches.length > 1) {
      body.query = { $and: matches }
    }

    if (sortArg !== undefined) {
      body.sort = sortArg
      parseFor(body, opts)

      if (!p.group.needPos) {
        delete body.sort
      }
    }

    p.query = parseFor(body, opts)

    if (p.unwind && elems.length > 0) {
      p.unwind.match = parseFor({ query: elems.length === 1 ? elems[0] : { $and: elems } }, opts)
    }

    return p
  }

  /** finish runs the stages after the group and cuts the page. */
  finish(rows: Doc[]): { rows: Doc[]; next: string; total: number } {
    let offset = 0

    if (this.paging.after !== '') {
      const c = readCursor(this.paging.after)

      if (c.h !== this.hash) {
        throw new NdbError('cursor_mismatch', 'the cursor was made for a different pipeline')
      }

      offset = c.n as number
    }

    for (const st of this.post) {
      rows = applyStage(st, rows)
    }

    const total = rows.length
    const start = Math.min(offset + this.paging.skip, rows.length)
    let end = rows.length
    let next = ''

    if (this.paging.limit > 0 && start + this.paging.limit < end) {
      end = start + this.paging.limit
      next = base64url(JSON.stringify({ h: this.hash, n: end }))
    }

    return { rows: rows.slice(start, end), next, total }
  }
}

/** beforeGroup takes a $match or the one $sort before the group; it gives the sort. */
function beforeGroup(name: string, arg: unknown, matches: unknown[], sortArg: unknown): unknown {
  if (name === '$match') {
    matches.push(arg)

    return sortArg
  }

  if (name === '$sort') {
    if (sortArg !== undefined) {
      throw bad('only one $sort stage is allowed before $group')
    }

    return arg
  }

  if (name === '$having') {
    throw bad('$having filters the groups, after $group; before it, use $match')
  }

  throw bad(name + ' before $group is not supported: use $match and $sort')
}

// A pipeline with no $group is a find.

export type Page = { rows: Doc[]; next: string; total: number }

export class FindPipeline {
  paging!: Paging
  where: unknown[] = []
  sort: unknown = undefined
  fields: string[] = []
  drop: Stage | null = null
  skip = 0
  limit = -1
  hash = ''

  /** parse gives null when the pipeline has a $group (or can not be read). */
  static parse(top: Doc): FindPipeline | null {
    const stages = top.pipeline

    if (!Array.isArray(stages) || stages.length === 0 || stages.some((s) => !isObject(s) || '$group' in s)) {
      return null
    }

    for (const k of Object.keys(top)) {
      if (!TOP_KEYS.includes(k)) {
        throw bad('unknown key "' + k + '"')
      }
    }

    const f = new FindPipeline()

    f.hash = hash64(JSON.stringify(stages))
    f.paging = parsePaging(top)

    let windowed = false
    let projected = false

    for (const raw of stages) {
      const [name, arg] = stageOf(raw)

      if ((name === '$match' || name === '$sort') && (windowed || projected)) {
        throw bad(name + ' after $skip, $limit or $project is not supported: put it first')
      }

      if (name === '$match') {
        f.where.push(arg)
      } else if (name === '$sort') {
        if (f.sort !== undefined) {
          throw bad('only one $sort stage is allowed')
        }

        f.sort = arg
      } else if (name === '$skip' || name === '$limit') {
        windowed = true
        f.window(name, arg)
      } else if (name === '$project') {
        if (projected) {
          throw bad('only one $project stage is allowed')
        }

        projected = true
        f.project(arg)
      } else if (name === '$having') {
        throw bad('$having filters the groups of a $group: use $match')
      } else {
        throw bad('$unwind needs a $group stage after it')
      }
    }

    parseFor(f.body({}), {})

    return f
  }

  private window(name: string, arg: unknown): void {
    if (typeof arg !== 'number' || !Number.isInteger(arg) || arg < 0 || (name === '$limit' && arg === 0)) {
      throw bad(name + ' must be a positive integer')
    }

    if (name === '$skip') {
      this.skip += arg

      if (this.limit >= 0) {
        this.limit = Math.max(this.limit - arg, 0)
      }

      return
    }

    if (this.limit < 0 || arg < this.limit) {
      this.limit = arg
    }
  }

  private project(arg: unknown): void {
    const st = compileProject(arg)

    if (st.drop) {
      this.drop = st

      return
    }

    if (!st.noID) {
      this.fields.push('_id')
    }

    this.fields.push(...st.fields!)
  }

  body(keys: Doc): Doc {
    const body: Doc = {}

    if (this.where.length === 1) {
      body.query = this.where[0]
    } else if (this.where.length > 1) {
      body.query = { $and: this.where }
    }

    if (this.sort !== undefined) {
      body.sort = this.sort
    }

    if (this.fields.length > 0) {
      body.fields = this.fields
    }

    return { ...body, ...keys }
  }

  /** run gives the page of the pipeline; find is the search of the collection. */
  async run(find: (body: Doc) => Promise<Page>): Promise<Page> {
    let after = this.paging.after
    let seen = 0

    if (this.limit >= 0 && after !== '') {
      const c = readCursor(after)

      if (c.h !== this.hash) {
        throw new NdbError('cursor_mismatch', 'the cursor was made for a different pipeline')
      }

      after = typeof c.a === 'string' ? c.a : ''
      seen = c.n as number
    }

    const keys: Doc = { count: this.paging.count }

    if (after !== '') {
      keys.after = after
    }

    let skip = this.paging.skip

    if (this.paging.after === '') {
      skip += this.skip
    }

    let limit = this.paging.limit
    let none = false

    if (this.limit >= 0) {
      seen += this.paging.skip

      let left = this.limit - seen

      if (left <= 0) {
        none = true
        skip = 0
        left = 1
      }

      if (limit === 0 || left < limit) {
        limit = left
      }
    }

    if (skip > 0) {
      keys.skip = skip
    }

    if (limit > 0) {
      keys.limit = limit
    }

    const page = await find(this.body(keys))
    let { rows, next } = page
    let total = Math.max(page.total - this.skip, 0)

    if (none) {
      rows = []
      next = ''
    }

    if (this.limit >= 0) {
      total = Math.min(total, this.limit)
    }

    if (this.drop) {
      const drop = this.drop

      rows = rows.map((r) => projectRow(drop, r))
    }

    if (this.limit < 0 || next === '') {
      return { rows, next, total }
    }

    const done = seen + rows.length

    if (done >= this.limit) {
      return { rows, next: '', total }
    }

    return { rows, next: base64url(JSON.stringify({ a: next, n: done, h: this.hash })), total }
  }
}

/** parseAggregate reads an aggregate body: a find pipeline, or one with a $group. */
export function parseAggregate(body: unknown, opts: QueryOptions): FindPipeline | Pipeline {
  if (!isObject(body)) {
    throw bad('body is not a JSON object')
  }

  return FindPipeline.parse(body) ?? Pipeline.parse(body, opts)
}
