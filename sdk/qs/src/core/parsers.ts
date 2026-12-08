import type { Options } from './options'

export interface ParserSpec<T> {
  parse: (value: string) => T | null
  serialize: (value: T) => string
  eq?: (a: T, b: T) => boolean
}

export interface Parser<T> {
  readonly parse: (value: string) => T | null
  readonly serialize: (value: T) => string
  readonly eq: (a: T, b: T) => boolean
  readonly options: Options
  withOptions: (options: Options) => Parser<T>
  withDefault: (value: T) => ParserWithDefault<T>
}

export interface ParserWithDefault<T> {
  readonly parse: (value: string) => T | null
  readonly serialize: (value: T) => string
  readonly eq: (a: T, b: T) => boolean
  readonly options: Options
  readonly defaultValue: T
  withOptions: (options: Options) => ParserWithDefault<T>
}

// eslint-disable-next-line @typescript-eslint/no-explicit-any
export type AnyParser = Parser<any> | ParserWithDefault<any>

export type ParserMap = Record<string, AnyParser>

// A parser with a default never gives null.
export type ValueOf<P> = P extends ParserWithDefault<infer T>
  ? T
  : P extends Parser<infer T>
    ? T | null
    : never

export type ValuesOf<M extends ParserMap> = { [K in keyof M]: ValueOf<M[K]> }

type FullSpec<T> = Required<ParserSpec<T>>

function build<T>(spec: FullSpec<T>, options: Options): Parser<T> {
  return {
    parse: spec.parse,
    serialize: spec.serialize,
    eq: spec.eq,
    options,
    withOptions: (next) => build(spec, { ...options, ...next }),
    withDefault: (value) => buildWithDefault(spec, options, value),
  }
}

function buildWithDefault<T>(spec: FullSpec<T>, options: Options, defaultValue: T): ParserWithDefault<T> {
  return {
    parse: spec.parse,
    serialize: spec.serialize,
    eq: spec.eq,
    options,
    defaultValue,
    withOptions: (next) => buildWithDefault(spec, { ...options, ...next }, defaultValue),
  }
}

export function createParser<T>(spec: ParserSpec<T>): Parser<T> {
  return build({ eq: (a, b) => a === b, ...spec }, {})
}

export const parseAsString = createParser<string>({
  parse: (value) => value,
  serialize: (value) => value,
})

export const parseAsInteger = createParser<number>({
  parse: (value) => (/^-?\d+$/.test(value) ? Number.parseInt(value, 10) : null),
  serialize: (value) => Math.round(value).toFixed(0),
})

export const parseAsFloat = createParser<number>({
  parse: (value) => {
    if (value.trim() === '') {
      return null
    }

    const number = Number(value)

    return Number.isFinite(number) ? number : null
  },
  serialize: (value) => String(value),
})

export const parseAsBoolean = createParser<boolean>({
  parse: (value) => {
    if (value === 'true') {
      return true
    }

    return value === 'false' ? false : null
  },
  serialize: (value) => (value ? 'true' : 'false'),
})

const sameTime = (a: Date, b: Date) => a.getTime() === b.getTime()

export const parseAsIsoDateTime = createParser<Date>({
  parse: (value) => validDate(new Date(value)),
  serialize: (value) => value.toISOString(),
  eq: sameTime,
})

// A date with no time (2026-12-08), read as midnight UTC.
export const parseAsIsoDate = createParser<Date>({
  parse: (value) => (/^\d{4}-\d{2}-\d{2}$/.test(value) ? validDate(new Date(value + 'T00:00:00Z')) : null),
  serialize: (value) => value.toISOString().slice(0, 10),
  eq: sameTime,
})

// Milliseconds since the epoch.
export const parseAsTimestamp = createParser<Date>({
  parse: (value) => (/^-?\d+$/.test(value) ? validDate(new Date(Number(value))) : null),
  serialize: (value) => String(value.getTime()),
  eq: sameTime,
})

export function parseAsStringLiteral<const L extends readonly string[]>(list: L): Parser<L[number]> {
  return createParser<L[number]>({
    parse: (value) => (list.includes(value) ? value : null),
    serialize: (value) => value,
  })
}

export function parseAsNumberLiteral<const L extends readonly number[]>(list: L): Parser<L[number]> {
  return createParser<L[number]>({
    parse: (value) => {
      const number = Number(value)

      return value !== '' && list.includes(number) ? number : null
    },
    serialize: (value) => String(value),
  })
}

// Items in one key: ?tags=a,b,c. An item that holds the separator is escaped.
export function parseAsArrayOf<T>(item: Parser<T> | ParserWithDefault<T>, separator = ','): Parser<T[]> {
  const escaped = encodeURIComponent(separator)

  return createParser<T[]>({
    parse: (value) => {
      if (value === '') {
        return []
      }

      const out: T[] = []

      for (const part of value.split(separator)) {
        const parsed = item.parse(part.split(escaped).join(separator))

        if (parsed !== null) {
          out.push(parsed)
        }
      }

      return out
    },
    serialize: (values) => values.map((v) => item.serialize(v).split(separator).join(escaped)).join(separator),
    eq: (a, b) => a.length === b.length && a.every((v, i) => item.eq(v, b[i] as T)),
  })
}

// A JSON value. Give validate to check its shape: it returns the value, or null when it is wrong.
export function parseAsJson<T>(validate?: (value: unknown) => T | null): Parser<T> {
  return createParser<T>({
    parse: (value) => {
      try {
        const data: unknown = JSON.parse(value)

        return validate ? validate(data) : (data as T)
      } catch {
        return null
      }
    },
    serialize: (value) => JSON.stringify(value),
    eq: (a, b) => a === b || JSON.stringify(a) === JSON.stringify(b),
  })
}

function validDate(date: Date): Date | null {
  return Number.isNaN(date.getTime()) ? null : date
}
