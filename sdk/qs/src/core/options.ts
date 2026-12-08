export type HistoryMode = 'push' | 'replace'

export interface Options {
  // push adds a history entry; replace (the default) changes the current one.
  history?: HistoryMode

  // true (the default) changes only the URL; false also loads the page again.
  shallow?: boolean

  // true scrolls to the top after the URL changes.
  scroll?: boolean

  // The minimum time between two URL writes, in ms (default 50).
  throttleMs?: number

  // true (the default) removes the key when the value equals the default.
  clearOnDefault?: boolean
}

export type ResolvedOptions = Required<Options>

export const defaultOptions: ResolvedOptions = {
  history: 'replace',
  shallow: true,
  scroll: false,
  throttleMs: 50,
  clearOnDefault: true,
}

export function resolveOptions(...list: Array<Options | undefined>): ResolvedOptions {
  return Object.assign({}, defaultOptions, ...list.map(clean))
}

// Two writes in the same tick become one: the stronger option wins.
export function mergeOptions(a: ResolvedOptions | null, b: ResolvedOptions): ResolvedOptions {
  if (!a) {
    return b
  }

  return {
    history: a.history === 'push' || b.history === 'push' ? 'push' : 'replace',
    shallow: a.shallow && b.shallow,
    scroll: a.scroll || b.scroll,
    throttleMs: Math.max(a.throttleMs, b.throttleMs),
    clearOnDefault: b.clearOnDefault,
  }
}

function clean(options: Options | undefined): Options {
  const out: Options = {}

  if (!options) {
    return out
  }

  for (const [key, value] of Object.entries(options)) {
    if (value !== undefined) {
      (out as Record<string, unknown>)[key] = value
    }
  }

  return out
}
