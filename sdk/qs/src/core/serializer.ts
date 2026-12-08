import { resolveOptions } from './options'
import type { ParserMap, ValueOf } from './parsers'
import { renderSearch } from './search'
import { writeValue } from './value'

export type SerializeValues<M extends ParserMap> = { [K in keyof M]?: ValueOf<M[K]> | null }

type Base = string | URL | URLSearchParams

// Makes a link with the same parsers: serialize({ page: 2 }) is '?page=2'. With a base, the
// keys of the map change and the other keys stay.
export function createSerializer<M extends ParserMap>(map: M) {
  function serialize(values: SerializeValues<M>): string
  function serialize(base: Base, values: SerializeValues<M>): string

  function serialize(first: Base | SerializeValues<M>, second?: SerializeValues<M>): string {
    const hasBase = second !== undefined
    const base = hasBase ? (first as Base) : ''
    const values = (hasBase ? second : first) as SerializeValues<M>
    const { path, params, hash } = split(base)

    for (const key of Object.keys(map)) {
      if (!(key in values)) {
        continue
      }

      const parser = map[key]!
      const raw = writeValue(values[key], parser, resolveOptions(parser.options).clearOnDefault)

      if (raw === null) {
        params.delete(key)
      } else {
        params.set(key, raw)
      }
    }

    return path + renderSearch(params) + hash
  }

  return serialize
}

function split(base: Base) {
  if (base instanceof URLSearchParams) {
    return { path: '', params: new URLSearchParams(base), hash: '' }
  }

  if (base instanceof URL) {
    return { path: base.origin + base.pathname, params: new URLSearchParams(base.search), hash: base.hash }
  }

  const hashAt = base.indexOf('#')
  const hash = hashAt === -1 ? '' : base.slice(hashAt)
  const rest = hashAt === -1 ? base : base.slice(0, hashAt)
  const queryAt = rest.indexOf('?')
  const path = queryAt === -1 ? rest : rest.slice(0, queryAt)
  const params = new URLSearchParams(queryAt === -1 ? '' : rest.slice(queryAt + 1))

  return { path, params, hash }
}
