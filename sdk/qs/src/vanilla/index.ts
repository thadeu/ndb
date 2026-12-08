import { resolveOptions, type Options } from '../core/options'
import { parseAsString, type AnyParser, type ParserMap, type ValueOf, type ValuesOf } from '../core/parsers'
import { getStore, type Store } from '../core/store'
import { readValue, writeValue } from '../core/value'

export interface BindOptions extends Options {
  // A store of your own (tests, a second URL). The default is the shared store of the page.
  store?: Store
}

export type SetValue<T> = T | null | ((previous: T) => T | null)

export interface QueryState<T> {
  get: () => T
  set: (value: SetValue<T>, options?: Options) => Promise<URLSearchParams>
  subscribe: (listener: (value: T) => void) => () => void
}

export type SetValues<M extends ParserMap> =
  | Partial<{ [K in keyof M]: ValueOf<M[K]> | null }>
  | null
  | ((previous: ValuesOf<M>) => Partial<{ [K in keyof M]: ValueOf<M[K]> | null }> | null)

export interface QueryStates<M extends ParserMap> {
  get: () => ValuesOf<M>
  set: (values: SetValues<M>, options?: Options) => Promise<URLSearchParams>
  subscribe: (listener: (values: ValuesOf<M>) => void) => () => void
}

// One key of the URL as a typed value.
export function queryState<P extends AnyParser = typeof parseAsString>(
  key: string,
  parser?: P,
  options: BindOptions = {},
): QueryState<ValueOf<P>> {
  const map = { [key]: (parser ?? parseAsString) as P }
  const states = queryStates(map, options)

  return {
    get: () => states.get()[key] as ValueOf<P>,
    set: (value, setOptions) =>
      states.set(
        (previous) => {
          const next = typeof value === 'function'
            ? (value as (p: ValueOf<P>) => ValueOf<P> | null)(previous[key] as ValueOf<P>)
            : value

          return { [key]: next } as never
        },
        setOptions,
      ),
    subscribe: (listener) => states.subscribe((values) => listener(values[key] as ValueOf<P>)),
  }
}

// Many keys of the URL as one typed object. A set writes them in one URL change.
export function queryStates<M extends ParserMap>(map: M, options: BindOptions = {}): QueryStates<M> {
  const { store: own, ...bindOptions } = options
  const store = () => own ?? getStore()
  const keys = Object.keys(map)
  const get = () => readAll(store(), map)

  return {
    get,

    set: (values, setOptions) => {
      const next = typeof values === 'function' ? values(get()) : values
      const updates: Record<string, string | null> = {}

      for (const key of keys) {
        if (next !== null && !(key in next)) {
          continue
        }

        const parser = map[key]!
        const resolved = resolveOptions(parser.options, bindOptions, setOptions)
        const value = next === null ? null : (next as Record<string, unknown>)[key]

        updates[key] = writeValue(value, parser, resolved.clearOnDefault)
      }

      return store().set(updates, { ...pickOptions(map, keys), ...bindOptions, ...setOptions })
    },

    subscribe: (listener) => {
      const target = store()

      let last = snapshot(target, keys)

      return target.subscribe(() => {
        const now = snapshot(target, keys)

        if (now !== last) {
          last = now
          listener(readAll(target, map))
        }
      })
    },
  }
}

export function snapshot(store: Store, keys: string[]): string {
  return JSON.stringify(keys.map((key) => store.get(key)))
}

export function readAll<M extends ParserMap>(store: Store, map: M): ValuesOf<M> {
  const out: Record<string, unknown> = {}

  for (const [key, parser] of Object.entries(map)) {
    out[key] = readValue(store.get(key), parser)
  }

  return out as ValuesOf<M>
}

// The options set on the parsers (parseAsInteger.withOptions({ history: 'push' })).
function pickOptions(map: ParserMap, keys: string[]): Options {
  return Object.assign({}, ...keys.map((key) => map[key]!.options))
}
