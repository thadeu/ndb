/**
 * Date math on the time field, as in the daemon (internal/query/datemath.go):
 * "now", then any number of +N<unit> or -N<unit>, then an optional /<unit>
 * that rounds down, in UTC. Units: s m h d w M y; a week starts on Monday.
 */

import { invalid } from './errors.js'
import type { Instant } from './value.js'

export function isDateMath(s: string): boolean {
  return s.startsWith('now')
}

export function resolveDateMath(expr: string, nowMs: number): Instant {
  const bad = () => invalid(`bad date math "${expr}": use now, then +N or -N with a unit (s m h d w M y), then an optional /unit`)
  const d = new Date(nowMs)
  let rest = expr.slice(3)

  while (rest !== '' && rest[0] !== '/') {
    if (rest[0] !== '+' && rest[0] !== '-') {
      throw bad()
    }

    const sign = rest[0] === '-' ? -1 : 1
    let digits = 1

    while (digits < rest.length && rest[digits]! >= '0' && rest[digits]! <= '9') {
      digits++
    }

    if (digits === 1 || digits === rest.length) {
      throw bad()
    }

    if (!add(d, sign * Number(rest.slice(1, digits)), rest[digits]!)) {
      throw bad()
    }

    rest = rest.slice(digits + 1)
  }

  if (rest !== '') {
    if (rest.length !== 2 || !roundDown(d, rest[1]!)) {
      throw bad()
    }
  }

  const ms = d.getTime()
  const sec = Math.floor(ms / 1000)

  return { sec, ns: (ms - sec * 1000) * 1e6 }
}

function add(d: Date, n: number, unit: string): boolean {
  switch (unit) {
    case 's':
      d.setTime(d.getTime() + n * 1000)

      return true
    case 'm':
      d.setTime(d.getTime() + n * 60_000)

      return true
    case 'h':
      d.setTime(d.getTime() + n * 3_600_000)

      return true
    case 'd':
      d.setUTCDate(d.getUTCDate() + n)

      return true
    case 'w':
      d.setUTCDate(d.getUTCDate() + 7 * n)

      return true
    case 'M':
      d.setUTCMonth(d.getUTCMonth() + n)

      return true
    case 'y':
      d.setUTCFullYear(d.getUTCFullYear() + n)

      return true
  }

  return false
}

function roundDown(d: Date, unit: string): boolean {
  const y = d.getUTCFullYear()
  const mo = d.getUTCMonth()
  const day = d.getUTCDate()

  switch (unit) {
    case 's':
      d.setUTCMilliseconds(0)

      return true
    case 'm':
      d.setUTCSeconds(0, 0)

      return true
    case 'h':
      d.setUTCMinutes(0, 0, 0)

      return true
    case 'd':
      d.setTime(Date.UTC(y, mo, day))

      return true
    case 'w':
      d.setTime(Date.UTC(y, mo, day - ((d.getUTCDay() + 6) % 7)))

      return true
    case 'M':
      d.setTime(Date.UTC(y, mo, 1))

      return true
    case 'y':
      d.setTime(Date.UTC(y, 0, 1))

      return true
  }

  return false
}
