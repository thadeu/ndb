/**
 * Index keys: one string per value, so the stores (IndexedDB, SQLite, a
 * Map) keep a simple string index. The first character is the type. Numbers
 * and times are fixed-width ASCII, so their string order is their value
 * order on every store; a range uses the index for them only. Strings,
 * booleans and null use the index for equality.
 */

import { elements } from './query.js'
import { type Doc, Kind, type Value, isScalar } from './value.js'

/** SEP joins the parts of a compound key. */
export const SEP = '\x01'

export function encodeKey(v: Value): string | null {
  switch (v.k) {
    case Kind.Missing:
      return '0'
    case Kind.Null:
      return '1'
    case Kind.Number:
      return '2' + sortableNumber(v.n!)
    case Kind.String:
      return '3' + v.s!
    case Kind.Time:
      return '4' + String(v.sec! + 2e10).padStart(12, '0') + String(v.ns!).padStart(9, '0')
    case Kind.Bool:
      return v.b ? '71' : '70'
  }

  return null
}

const view = new DataView(new ArrayBuffer(8))

/** sortableNumber is 16 hex digits whose string order is the number order. */
function sortableNumber(n: number): string {
  view.setFloat64(0, n + 0)

  let hi = view.getUint32(0)
  let lo = view.getUint32(4)

  if (hi & 0x80000000) {
    hi = ~hi >>> 0
    lo = ~lo >>> 0
  } else {
    hi = (hi | 0x80000000) >>> 0
  }

  return hi.toString(16).padStart(8, '0') + lo.toString(16).padStart(8, '0')
}

/** rangeable tells if the keys of v keep their order as strings: numbers and times. */
export function rangeable(v: Value): boolean {
  return v.k === Kind.Number || v.k === Kind.Time
}

/** docKeys are the index keys of a document for field ("a" or "a,b"). */
export function docKeys(doc: Doc, field: string, isTime: (path: string) => boolean): string[] {
  const parts = field.split(',')
  let keys = ['']

  parts.forEach((path, i) => {
    const vals = elements(doc, path, isTime(path)).filter(isScalar)
    const enc = vals.length === 0 ? ['0'] : [...new Set(vals.map((v) => encodeKey(v)!))]

    keys = keys.flatMap((k) => enc.map((e) => (i === 0 ? e : k + SEP + e)))
  })

  if (parts.length === 1 && keys.length === 1 && keys[0] === '0') {
    return []
  }

  return keys
}

/** uniqueKeys are the keys a unique constraint checks: no missing or null part. */
export function uniqueKeys(doc: Doc, field: string, isTime: (path: string) => boolean): string[] {
  return docKeys(doc, field, isTime).filter((k) => k.split(SEP).every((p) => p !== '0' && p !== '1'))
}
