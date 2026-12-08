import { describe, expect, it } from 'vitest'

import {
  createParser,
  parseAsArrayOf,
  parseAsBoolean,
  parseAsFloat,
  parseAsInteger,
  parseAsIsoDate,
  parseAsIsoDateTime,
  parseAsJson,
  parseAsNumberLiteral,
  parseAsStringLiteral,
  parseAsTimestamp,
  readValue,
  writeValue,
} from '@/index'

describe('parsers', () => {
  it('reads integers and refuses other text', () => {
    expect(parseAsInteger.parse('42')).toBe(42)
    expect(parseAsInteger.parse('-3')).toBe(-3)
    expect(parseAsInteger.parse('4.2')).toBeNull()
    expect(parseAsInteger.parse('x')).toBeNull()
    expect(parseAsInteger.serialize(7)).toBe('7')
  })

  it('reads floats', () => {
    expect(parseAsFloat.parse('1.5')).toBe(1.5)
    expect(parseAsFloat.parse('')).toBeNull()
    expect(parseAsFloat.parse('abc')).toBeNull()
  })

  it('reads booleans', () => {
    expect(parseAsBoolean.parse('true')).toBe(true)
    expect(parseAsBoolean.parse('false')).toBe(false)
    expect(parseAsBoolean.parse('1')).toBeNull()
  })

  it('reads dates', () => {
    const date = new Date('2026-12-08T10:00:00.000Z')

    expect(parseAsIsoDateTime.parse(date.toISOString())?.getTime()).toBe(date.getTime())
    expect(parseAsIsoDateTime.parse('nope')).toBeNull()
    expect(parseAsIsoDate.serialize(date)).toBe('2026-12-08')
    expect(parseAsIsoDate.parse('2026-12-08')?.toISOString()).toBe('2026-12-08T00:00:00.000Z')
    expect(parseAsIsoDate.parse('2026-12-08T10:00')).toBeNull()
    expect(parseAsTimestamp.serialize(date)).toBe(String(date.getTime()))
    expect(parseAsIsoDateTime.eq(date, new Date(date.getTime()))).toBe(true)
  })

  it('reads literals', () => {
    const sort = parseAsStringLiteral(['asc', 'desc'] as const)
    const size = parseAsNumberLiteral([10, 25, 50] as const)

    expect(sort.parse('asc')).toBe('asc')
    expect(sort.parse('up')).toBeNull()
    expect(size.parse('25')).toBe(25)
    expect(size.parse('7')).toBeNull()
  })

  it('reads arrays and escapes the separator', () => {
    const tags = parseAsArrayOf(createParser<string>({ parse: (v) => v, serialize: (v) => v }))

    expect(tags.parse('a,b')).toEqual(['a', 'b'])
    expect(tags.parse('')).toEqual([])
    expect(tags.serialize(['a,b', 'c'])).toBe('a%2Cb,c')
    expect(tags.parse(tags.serialize(['a,b', 'c']))).toEqual(['a,b', 'c'])
    expect(parseAsArrayOf(parseAsInteger).parse('1,x,3')).toEqual([1, 3])
    expect(tags.eq(['a'], ['a'])).toBe(true)
  })

  it('reads JSON and checks its shape', () => {
    const point = parseAsJson((v) => (typeof v === 'object' && v !== null && 'x' in v ? (v as { x: number }) : null))

    expect(point.parse('{"x":1}')).toEqual({ x: 1 })
    expect(point.parse('{"y":1}')).toBeNull()
    expect(point.parse('{bad')).toBeNull()
  })

  it('gives the default for a missing or bad value', () => {
    const page = parseAsInteger.withDefault(1)

    expect(readValue(null, page)).toBe(1)
    expect(readValue('x', page)).toBe(1)
    expect(readValue('3', page)).toBe(3)
    expect(readValue(null, parseAsInteger)).toBeNull()
  })

  it('removes the key for null and for the default', () => {
    const page = parseAsInteger.withDefault(1)

    expect(writeValue(null, page, true)).toBeNull()
    expect(writeValue(1, page, true)).toBeNull()
    expect(writeValue(1, page, false)).toBe('1')
    expect(writeValue(2, page, true)).toBe('2')
  })

  it('keeps options and the default together', () => {
    const page = parseAsInteger.withOptions({ history: 'push' }).withDefault(1).withOptions({ shallow: false })

    expect(page.defaultValue).toBe(1)
    expect(page.options).toEqual({ history: 'push', shallow: false })
  })
})
