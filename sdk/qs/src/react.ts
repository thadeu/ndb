import { useCallback, useMemo, useRef, useSyncExternalStore } from 'react'

import type { Options } from './core/options'
import { parseAsString, type AnyParser, type ParserMap, type ValueOf, type ValuesOf } from './core/parsers'
import { getStore } from './core/store'
import { queryState, queryStates, readAll, snapshot, type BindOptions, type SetValue, type SetValues } from './vanilla'

export type { BindOptions, SetValue, SetValues }

const serverSnapshot = () => null

// useState, but the value lives in the URL: const [page, setPage] = useQueryState('page', parseAsInteger.withDefault(1))
export function useQueryState<P extends AnyParser = typeof parseAsString>(
  key: string,
  parser?: P,
  options: BindOptions = {},
) {
  const store = options.store ?? getStore()
  const latest = useRef({ parser, options })

  latest.current = { parser, options }

  const raw = useSyncExternalStore(
    store.subscribe,
    () => store.get(key),
    serverSnapshot,
  )

  const value = useMemo(() => queryState(key, parser, options).get(), [key, raw])

  const setValue = useCallback(
    (next: SetValue<ValueOf<P>>, setOptions?: Options) =>
      queryState(key, latest.current.parser, latest.current.options).set(next, setOptions),
    [key],
  )

  return [value, setValue] as const
}

// Many keys at once. setValues({ page: 1, q: null }) writes them in one URL change.
export function useQueryStates<M extends ParserMap>(map: M, options: BindOptions = {}) {
  const store = options.store ?? getStore()
  const keys = Object.keys(map)
  const latest = useRef({ map, options })

  latest.current = { map, options }

  const raw = useSyncExternalStore(
    store.subscribe,
    () => snapshot(store, keys),
    serverSnapshot,
  )

  const values: ValuesOf<M> = useMemo(() => readAll(store, map), [raw, store])

  const setValues = useCallback(
    (next: SetValues<M>, setOptions?: Options) =>
      queryStates(latest.current.map, latest.current.options).set(next, setOptions),
    [],
  )

  return [values, setValues] as const
}
