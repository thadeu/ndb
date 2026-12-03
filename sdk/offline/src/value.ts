/**
 * Values and their total order, as in the daemon (internal/query/value.go):
 *
 *   missing < null < number < string < time < object < array < bool
 *
 * Numbers by value, strings by their UTF-8 bytes, times by instant,
 * false < true. Objects and arrays by their canonical JSON (sorted keys).
 * An RFC 3339 string with a time is a time on every field.
 */

export enum Kind {
  Missing = 0,
  Null = 1,
  Number = 2,
  String = 3,
  Time = 4,
  Object = 5,
  Array = 6,
  Bool = 7,
}

export interface Value {
  k: Kind
  n?: number
  s?: string
  b?: boolean

  // A time: whole seconds since the epoch and the nanoseconds after them.
  sec?: number
  ns?: number

  // The JSON value, kept for cursors and output.
  raw?: unknown
}

export const MISSING: Value = { k: Kind.Missing }

export const NULL: Value = { k: Kind.Null, raw: null }

export type Doc = Record<string, unknown>

export function isObject(v: unknown): v is Doc {
  return v !== null && typeof v === 'object' && !Array.isArray(v)
}

/** fromJSON classifies a JSON value. isTime is the time field of the collection. */
export function fromJSON(v: unknown, isTime = false): Value {
  if (v === null) {
    return NULL
  }

  switch (typeof v) {
    case 'number':
      return { k: Kind.Number, n: v + 0, raw: v }
    case 'string':
      if (isTime || timeShaped(v)) {
        const t = parseTime(v)

        if (t) {
          return { k: Kind.Time, sec: t.sec, ns: t.ns, raw: v }
        }
      }

      return { k: Kind.String, s: v, raw: v }
    case 'boolean':
      return { k: Kind.Bool, b: v, raw: v }
    case 'object':
      return Array.isArray(v) ? { k: Kind.Array, s: canon(v), raw: v } : { k: Kind.Object, s: canon(v), raw: v }
  }

  return MISSING
}

/** timeShaped is the cheap test of 2006-01-02T15:04:05 before a parse. */
function timeShaped(s: string): boolean {
  if (s.length < 20 || s[4] !== '-' || s[7] !== '-' || (s[10] !== 'T' && s[10] !== 't') || s[13] !== ':' || s[16] !== ':') {
    return false
  }

  for (const i of [0, 1, 2, 3, 5, 6, 8, 9, 11, 12, 14, 15, 17, 18]) {
    const c = s.charCodeAt(i)

    if (c < 48 || c > 57) {
      return false
    }
  }

  return true
}

export interface Instant {
  sec: number
  ns: number
}

const RFC3339 = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(?:([Zz])|([+-])(\d{2}):(\d{2}))$/

/** parseTime reads RFC 3339 with an optional fraction, in the years 1678 to 2261. */
export function parseTime(s: string): Instant | null {
  if (s.length < 20) {
    return null
  }

  const m = RFC3339.exec(s)

  if (!m) {
    return null
  }

  const [y, mo, d, h, mi, se] = [m[1], m[2], m[3], m[4], m[5], m[6]].map(Number) as [number, number, number, number, number, number]

  if (mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) || h > 23 || mi > 59 || se > 59) {
    return null
  }

  let offset = 0

  if (!m[8]) {
    const oh = Number(m[10])
    const om = Number(m[11])

    if (oh > 23 || om > 59) {
      return null
    }

    offset = (oh * 60 + om) * 60 * (m[9] === '-' ? -1 : 1)
  }

  const sec = Date.UTC(y, mo - 1, d, h, mi, se) / 1000 - offset
  const ns = m[7] ? Number(m[7].padEnd(9, '0')) : 0
  const year = new Date(sec * 1000).getUTCFullYear()

  if (year < 1678 || year > 2261) {
    return null
  }

  return { sec, ns }
}

/** parseDay reads YYYY-MM-DD as the start of the day in UTC. */
export function parseDay(s: string): Instant | null {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s)

  if (!m) {
    return null
  }

  const [y, mo, d] = [Number(m[1]), Number(m[2]), Number(m[3])]

  if (mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) || y < 1678 || y > 2261) {
    return null
  }

  return { sec: Date.UTC(y, mo - 1, d) / 1000, ns: 0 }
}

function daysIn(y: number, mo: number): number {
  return new Date(Date.UTC(y, mo, 0)).getUTCDate()
}

/** formatTime is RFC 3339 in UTC with the fraction trimmed, as Go's RFC3339Nano. */
export function formatTime(t: Instant): string {
  const base = new Date(t.sec * 1000).toISOString().slice(0, 19)

  if (t.ns === 0) {
    return base + 'Z'
  }

  return base + '.' + String(t.ns).padStart(9, '0').replace(/0+$/, '') + 'Z'
}

export function timeValue(t: Instant): Value {
  return { k: Kind.Time, sec: t.sec, ns: t.ns, raw: formatTime(t) }
}

export function instantOf(ms: number): Instant {
  const sec = Math.floor(ms / 1000)

  return { sec, ns: Math.round((ms - sec * 1000) * 1e6) }
}

/** compare is the total order: kinds first, then values of one kind. */
export function compare(a: Value, b: Value): number {
  if (a.k !== b.k) {
    return a.k < b.k ? -1 : 1
  }

  switch (a.k) {
    case Kind.Number:
      return sign(a.n! - b.n!)
    case Kind.Time:
      return a.sec !== b.sec ? sign(a.sec! - b.sec!) : sign(a.ns! - b.ns!)
    case Kind.String:
    case Kind.Object:
    case Kind.Array:
      return compareText(a.s!, b.s!)
    case Kind.Bool:
      return a.b === b.b ? 0 : a.b ? 1 : -1
  }

  return 0
}

function sign(d: number): number {
  return d < 0 ? -1 : d > 0 ? 1 : 0
}

/**
 * compareText orders strings by their UTF-8 bytes, which is the order of
 * the code points. UTF-16 units differ from it only for a surrogate against
 * a unit at U+E000 or above.
 */
export function compareText(a: string, b: string): number {
  if (a === b) {
    return 0
  }

  const n = Math.min(a.length, b.length)

  for (let i = 0; i < n; i++) {
    let x = a.charCodeAt(i)
    let y = b.charCodeAt(i)

    if (x === y) {
      continue
    }

    x = x >= 0xd800 && x <= 0xdfff ? x + 0x2000 : x >= 0xe000 ? x - 0x800 : x
    y = y >= 0xd800 && y <= 0xdfff ? y + 0x2000 : y >= 0xe000 ? y - 0x800 : y

    return x < y ? -1 : 1
  }

  return a.length < b.length ? -1 : a.length > b.length ? 1 : 0
}

/** isScalar tells if a value can be an index key. */
export function isScalar(v: Value): boolean {
  return v.k === Kind.Null || v.k === Kind.Number || v.k === Kind.String || v.k === Kind.Time || v.k === Kind.Bool
}

/** canon is JSON with sorted keys and normalized numbers. */
export function canon(v: unknown): string {
  if (Array.isArray(v)) {
    return '[' + v.map(canon).join(',') + ']'
  }

  if (isObject(v)) {
    return '{' + Object.keys(v).sort(compareText).map((k) => JSON.stringify(k) + ':' + canon(v[k])).join(',') + '}'
  }

  if (typeof v === 'number') {
    return formatNumber(v)
  }

  return JSON.stringify(v ?? null)
}

/** formatNumber is Go's strconv.FormatFloat(f, 'g', -1, 64). */
export function formatNumber(f: number): string {
  if (f === 0) {
    return '0'
  }

  const exp = Math.floor(Math.log10(Math.abs(f)))

  if (exp < -4 || exp >= 21) {
    return f.toExponential().replace(/e([+-])(\d)$/, 'e$10$2')
  }

  return String(f)
}

/** utf8Length is the number of UTF-8 bytes of s. */
export function utf8Length(s: string): number {
  let n = 0

  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i)

    if (c < 0x80) {
      n += 1
    } else if (c < 0x800) {
      n += 2
    } else if (c >= 0xd800 && c <= 0xdbff) {
      n += 4
      i++
    } else {
      n += 3
    }
  }

  return n
}
