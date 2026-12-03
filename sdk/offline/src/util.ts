/** Small helpers: UUIDv7 ids and durations. */

import { NdbError } from './errors.js'

let lastMs = 0
let counter = 0

function randomBytes(n: number): number[] {
  const c = (globalThis as { crypto?: { getRandomValues?: (a: Uint8Array) => Uint8Array } }).crypto

  if (c?.getRandomValues) {
    return [...c.getRandomValues(new Uint8Array(n))]
  }

  return Array.from({ length: n }, () => Math.floor(Math.random() * 256))
}

/** newID is a UUIDv7: time ordered, as the daemon makes. No crypto API is needed. */
export function newID(now = Date.now()): string {
  if (now <= lastMs) {
    counter = (counter + 1) & 0xfff
    now = lastMs
  } else {
    lastMs = now
    counter = randomBytes(1)[0]! & 0x7f
  }

  const b = randomBytes(16)
  let ms = now

  for (let i = 5; i >= 0; i--) {
    b[i] = ms % 256
    ms = Math.floor(ms / 256)
  }

  b[6] = 0x70 | (counter >> 8)
  b[7] = counter & 0xff
  b[8] = 0x80 | (b[8]! & 0x3f)

  const hex = b.map((x) => x.toString(16).padStart(2, '0')).join('')

  return hex.slice(0, 8) + '-' + hex.slice(8, 12) + '-' + hex.slice(12, 16) + '-' + hex.slice(16, 20) + '-' + hex.slice(20)
}

const UNIT_MS: Record<string, number> = { ns: 1e-6, us: 1e-3, 'µs': 1e-3, ms: 1, s: 1000, m: 60_000, h: 3_600_000 }

/**
 * parseDuration reads a duration of the daemon: "30d", "2w", or Go units
 * ("1h30m", "90s", "500ms"). A number is seconds. It gives milliseconds.
 */
export function parseDuration(d: number | string): number {
  if (typeof d === 'number') {
    if (!(d > 0)) {
      throw new NdbError('invalid_duration', 'duration must be positive: ' + d)
    }

    return d * 1000
  }

  const s = d.trim()
  const day = /^(\d+)([dw])$/.exec(s)

  if (day) {
    const ms = Number(day[1]) * (day[2] === 'd' ? 86_400_000 : 604_800_000)

    if (ms <= 0) {
      throw new NdbError('invalid_duration', 'duration must be positive: ' + s)
    }

    return ms
  }

  if (!/^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/.test(s)) {
    throw new NdbError('invalid_duration', 'bad duration: ' + s)
  }

  let ms = 0

  for (const m of s.matchAll(/(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)/g)) {
    ms += Number(m[1]) * UNIT_MS[m[2]!]!
  }

  if (ms <= 0) {
    throw new NdbError('invalid_duration', 'duration must be positive: ' + s)
  }

  return ms
}
