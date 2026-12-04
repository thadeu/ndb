/**
 * The write operators of an update, as in the daemon
 * (internal/collection/ops.go): $set, $setOnInsert, $unset, $inc, $push,
 * $pull, $min, $max. Two operators on one field (or on a field and its
 * parent) are a conflict.
 */

import { NdbError } from './errors.js'
import { parseWhere } from './query.js'
import { type Doc, Kind, canon, compare, fromJSON, isObject } from './value.js'

export const WRITE_OPS = ['$set', '$setOnInsert', '$unset', '$inc', '$push', '$pull', '$min', '$max']

const FILTER_OPS = ['$and', '$or', '$nor', '$not']

export interface FieldOp {
  op: string
  path: string
  val: unknown
  pull?: (el: unknown) => boolean
}

function fail(code: string, message: string): NdbError {
  return new NdbError(code, message)
}

/** isBinary is true for bytes, which JSON can not keep: a Blob, an ArrayBuffer or a typed array. */
function isBinary(v: unknown): boolean {
  if (v instanceof ArrayBuffer || ArrayBuffer.isView(v)) {
    return true
  }

  return typeof Blob !== 'undefined' && v instanceof Blob
}

/**
 * checkDollarKeys refuses a field name that starts with $ at any depth ($blob
 * is a blob reference), and a binary value: it would be lost (a Blob as {}).
 */
export function checkDollarKeys(v: unknown, prefix = ''): void {
  if (isBinary(v)) {
    throw fail('invalid_doc', 'field "' + prefix + '" is binary (Blob, ArrayBuffer or typed array): keep it with db.blob.put and put the reference in the document')
  }

  if (Array.isArray(v)) {
    for (const el of v) {
      checkDollarKeys(el, prefix)
    }

    return
  }

  if (!isObject(v)) {
    return
  }

  for (const [k, child] of Object.entries(v)) {
    const path = prefix ? prefix + '.' + k : k

    if (k.startsWith('$') && k !== '$blob') {
      throw fail('invalid_field', 'field "' + path + '" starts with $')
    }

    checkDollarKeys(child, path)
  }
}

/** compileOps checks the operators of an update. */
export function compileOps(update: unknown): FieldOp[] {
  if (!isObject(update) || Object.keys(update).length === 0) {
    throw fail('no_update', 'update needs a write operator (' + WRITE_OPS.join(', ') + ')')
  }

  for (const k of Object.keys(update)) {
    if (!WRITE_OPS.includes(k)) {
      throw fail('unknown_operator', k + ' is not a write operator; a filter goes in query')
    }
  }

  const out: FieldOp[] = []

  for (const name of WRITE_OPS) {
    if (!(name in update)) {
      continue
    }

    const fields = update[name]

    if (!isObject(fields)) {
      throw fail('invalid_field', name + ' needs an object of fields')
    }

    for (const path of Object.keys(fields).sort()) {
      checkOpPath(name, path)
      out.push(newFieldOp(name, path, fields[path]))
    }
  }

  for (let i = 0; i < out.length; i++) {
    for (const b of out.slice(i + 1)) {
      const a = out[i]!

      if (a.path === b.path || a.path.startsWith(b.path + '.') || b.path.startsWith(a.path + '.')) {
        throw fail('conflicting_update', a.op + ' and ' + b.op + ' both write ' + a.path)
      }
    }
  }

  return out
}

/** checkFilter refuses a write operator in a filter. */
export function checkFilter(query: Doc): void {
  for (const k of Object.keys(query)) {
    if (WRITE_OPS.includes(k)) {
      throw fail('unknown_operator', k + ' is a write operator; it goes in update, not in query')
    }

    if (k.startsWith('$') && !FILTER_OPS.includes(k)) {
      throw fail('unknown_operator', k + ' is not a filter operator')
    }
  }
}

function checkOpPath(op: string, path: string): void {
  const parts = path.split('.')

  for (const p of parts) {
    if (p === '') {
      throw fail('invalid_field', op + ': bad field path "' + path + '"')
    }

    if (p.startsWith('$')) {
      throw fail('invalid_field', op + ': field "' + path + '" starts with $')
    }
  }

  if (parts[0] === '_v') {
    throw fail('invalid_field', op + ': _v is the document version and cannot be written')
  }

  if (parts[0] === '_id') {
    throw fail('immutable_id', '_id cannot change')
  }
}

function newFieldOp(op: string, path: string, val: unknown): FieldOp {
  const fo: FieldOp = { op, path, val }

  switch (op) {
    case '$set':
    case '$setOnInsert':
      checkDollarKeys(val, path)
      break
    case '$inc':
      if (typeof val !== 'number' || !Number.isFinite(val)) {
        throw fail('invalid_field', '$inc.' + path + ' needs a number')
      }

      break
    case '$push':
      if (isObject(val) && '$each' in val) {
        if (!Array.isArray(val.$each) || Object.keys(val).length !== 1) {
          throw fail('invalid_field', '$push.' + path + ': $each needs an array and nothing else')
        }

        checkDollarKeys(val.$each, path)
      } else {
        checkDollarKeys(val, path)
      }

      break
    case '$pull':
      try {
        fo.pull = pullTest(val)
      } catch (err) {
        throw fail('invalid_field', '$pull.' + path + ': ' + (err as Error).message)
      }

      break
    case '$min':
    case '$max': {
      const k = fromJSON(val).k

      if (k !== Kind.Number && k !== Kind.String && k !== Kind.Time) {
        throw fail('invalid_field', op + '.' + path + ' needs a number or a string')
      }
    }
  }

  return fo
}

function pullTest(val: unknown): (el: unknown) => boolean {
  if (isObject(val)) {
    const keys = Object.keys(val)
    const where = keys.some((k) => FILTER_OPS.includes(k)) || keys.every((k) => !k.startsWith('$'))

    if (where) {
      const q = parseWhere(val)

      return (el) => isObject(el) && q.match(el)
    }
  }

  const q = parseWhere({ v: val })

  return (el) => q.match({ v: el })
}

export function getPath(m: Doc, path: string): { exists: boolean; val: unknown } {
  let cur: unknown = m

  for (const k of path.split('.')) {
    if (!isObject(cur) || !Object.prototype.hasOwnProperty.call(cur, k)) {
      return { exists: false, val: undefined }
    }

    cur = cur[k]
  }

  return { exists: true, val: cur }
}

export function setPath(m: Doc, path: string, val: unknown): void {
  const parts = path.split('.')
  let obj = m

  for (const p of parts.slice(0, -1)) {
    if (!Object.prototype.hasOwnProperty.call(obj, p)) {
      const child: Doc = {}

      obj[p] = child
      obj = child

      continue
    }

    const next = obj[p]

    if (!isObject(next)) {
      throw fail('invalid_path', path + ': ' + p + ' is not an object')
    }

    obj = next
  }

  obj[parts[parts.length - 1]!] = val
}

function unsetPath(m: Doc, path: string): void {
  const parts = path.split('.')
  let obj = m

  for (const p of parts.slice(0, -1)) {
    const next = obj[p]

    if (!isObject(next)) {
      return
    }

    obj = next
  }

  delete obj[parts[parts.length - 1]!]
}

/** applyOps changes m in place and tells whether anything changed. insert runs $setOnInsert. */
export function applyOps(m: Doc, ops: FieldOp[], insert = false): boolean {
  let changed = false

  for (const o of ops) {
    if (applyOp(m, o, insert)) {
      changed = true
    }
  }

  return changed
}

function applyOp(m: Doc, o: FieldOp, insert: boolean): boolean {
  const { exists, val: cur } = getPath(m, o.path)

  switch (o.op) {
    case '$setOnInsert':
      if (!insert) {
        return false
      }

    // falls through
    case '$set':
      if (exists && canon(cur) === canon(o.val)) {
        return false
      }

      setPath(m, o.path, structuredCopy(o.val))

      return true
    case '$unset':
      if (!exists) {
        return false
      }

      unsetPath(m, o.path)

      return true
    case '$inc':
      return inc(m, o, cur, exists)
    case '$push':
      return push(m, o, cur, exists)
    case '$pull':
      return pull(m, o, cur, exists)
  }

  return bound(m, o, cur, exists)
}

function inc(m: Doc, o: FieldOp, cur: unknown, exists: boolean): boolean {
  const delta = o.val as number
  let base = 0

  if (exists) {
    if (typeof cur !== 'number') {
      throw fail('invalid_field', '$inc.' + o.path + ': the field is not a number')
    }

    base = cur
  }

  const sum = base + delta

  if (Number.isInteger(base) && Number.isInteger(delta) && !Number.isSafeInteger(sum)) {
    throw fail('invalid_field', '$inc.' + o.path + ': integer overflow: the result is out of the safe integer range')
  }

  if (!Number.isFinite(sum)) {
    throw fail('invalid_field', '$inc.' + o.path + ': the result is not a finite number')
  }

  if (exists && sum === base) {
    return false
  }

  setPath(m, o.path, sum)

  return true
}

function push(m: Doc, o: FieldOp, cur: unknown, exists: boolean): boolean {
  let arr: unknown[] = []

  if (exists) {
    if (!Array.isArray(cur)) {
      throw fail('invalid_field', '$push.' + o.path + ': the field is not an array')
    }

    arr = cur
  }

  const add = isObject(o.val) && '$each' in o.val ? (o.val.$each as unknown[]) : [o.val]

  setPath(m, o.path, [...arr, ...add.map(structuredCopy)])

  return true
}

function pull(m: Doc, o: FieldOp, cur: unknown, exists: boolean): boolean {
  if (!exists) {
    return false
  }

  if (!Array.isArray(cur)) {
    throw fail('invalid_field', '$pull.' + o.path + ': the field is not an array')
  }

  const out = cur.filter((el) => !o.pull!(el))

  if (out.length === cur.length) {
    return false
  }

  setPath(m, o.path, out)

  return true
}

function bound(m: Doc, o: FieldOp, cur: unknown, exists: boolean): boolean {
  if (!exists) {
    setPath(m, o.path, o.val)

    return true
  }

  const a = fromJSON(cur)
  const b = fromJSON(o.val)

  if (a.k !== b.k) {
    throw fail('invalid_field', o.op + '.' + o.path + ': the field and the value are not the same type')
  }

  const d = compare(b, a)

  if ((o.op === '$min' && d >= 0) || (o.op === '$max' && d <= 0)) {
    return false
  }

  setPath(m, o.path, o.val)

  return true
}

/** structuredCopy copies a JSON value, so a stored document never shares objects with the caller. */
export function structuredCopy<T>(v: T): T {
  return v === undefined ? v : (JSON.parse(JSON.stringify(v)) as T)
}
