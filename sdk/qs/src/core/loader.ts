import type { ParserMap, ValuesOf } from './parsers'
import { toSearchParams, type SearchInput } from './search'
import { readValue } from './value'

// Reads the values on the server (or anywhere) with the same parsers as the client.
// The input is a URL, a query string, URLSearchParams, a Request, or a record such as
// the searchParams of Next.js.
export function createLoader<M extends ParserMap>(map: M) {
  return function load(input: SearchInput): ValuesOf<M> {
    const params = toSearchParams(input)
    const out: Record<string, unknown> = {}

    for (const [key, parser] of Object.entries(map)) {
      out[key] = readValue(params.get(key), parser)
    }

    return out as ValuesOf<M>
  }
}
