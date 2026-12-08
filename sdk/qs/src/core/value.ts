import type { AnyParser, ValueOf } from './parsers'

export function readValue<P extends AnyParser>(raw: string | null, parser: P): ValueOf<P> {
  const fallback = 'defaultValue' in parser ? parser.defaultValue : null

  if (raw === null) {
    return fallback
  }

  const value = parser.parse(raw)

  return (value === null ? fallback : value) as ValueOf<P>
}

// null and undefined remove the key. The default value also removes it when clearOnDefault is on.
export function writeValue(value: unknown, parser: AnyParser, clearOnDefault: boolean): string | null {
  if (value === null || value === undefined) {
    return null
  }

  if (clearOnDefault && 'defaultValue' in parser && parser.eq(value, parser.defaultValue)) {
    return null
  }

  return parser.serialize(value)
}
