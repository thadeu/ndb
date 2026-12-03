/**
 * React hooks for @ndbcorp/offline: the same on the web, in Next.js and in
 * React Native. A hook reads once, then again after each write to its
 * collection (in this tab or, on the web, in another one).
 *
 *   <NdbProvider db={db}><App /></NdbProvider>
 *
 *   const { rows, loading } = useSearch('todos', { query: { done: false } })
 *
 * On the server there is no store: the hooks give loading: true and do not
 * read, so the first client render matches the server HTML.
 */

import { createContext, createElement, type ReactNode, useContext, useEffect, useMemo, useRef, useSyncExternalStore } from 'react'
import type { AggregateOptions, Collection, SearchBody, SearchResult } from './collection.js'
import type { Ndb } from './ndb.js'
import type { Doc } from './value.js'

const NdbContext = createContext<Ndb | null>(null)

export function NdbProvider(props: { db: Ndb; children?: ReactNode }): ReactNode {
  return createElement(NdbContext.Provider, { value: props.db }, props.children)
}

/** useNdb gives the database of the nearest NdbProvider. */
export function useNdb(): Ndb {
  const db = useContext(NdbContext)

  if (!db) {
    throw new Error('ndb offline: useNdb needs an <NdbProvider db={db}> above it')
  }

  return db
}

export interface Live<T> {
  data: T | undefined
  loading: boolean
  error: Error | null
}

const LOADING: Live<never> = { data: undefined, loading: true, error: null }

/**
 * LiveQuery runs load when the first component subscribes, and again after
 * each change of the collection. Many changes in one tick give one read.
 */
class LiveQuery<T> {
  private state: Live<T> = LOADING
  private listeners = new Set<() => void>()
  private stop: (() => void) | null = null
  private run = 0
  private queued = false

  /** filter limits the changes that read again (null: all); prev keeps its data while this one loads. */
  constructor(
    private coll: Collection,
    private load: () => Promise<T>,
    private filter: Doc | null = null,
    prev?: Live<T>,
  ) {
    if (prev?.data !== undefined) {
      this.state = { data: prev.data, loading: true, error: null }
    }
  }

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn)

    if (!this.stop) {
      this.stop = this.coll.watch(this.filter, () => this.refresh())
      this.refresh()
    }

    return () => {
      this.listeners.delete(fn)

      if (this.listeners.size === 0) {
        this.stop?.()
        this.stop = null
      }
    }
  }

  snapshot = (): Live<T> => this.state

  private refresh(): void {
    if (this.queued) {
      return
    }

    this.queued = true

    queueMicrotask(() => {
      this.queued = false

      const run = ++this.run

      this.load().then(
        (data) => this.set(run, { data, loading: false, error: null }),
        (error: unknown) => this.set(run, { data: this.state.data, loading: false, error: error instanceof Error ? error : new Error(String(error)) }),
      )
    })
  }

  private set(run: number, state: Live<T>): void {
    if (run !== this.run) {
      return
    }

    this.state = state

    for (const fn of [...this.listeners]) {
      fn()
    }
  }
}

const serverSnapshot = (): Live<never> => LOADING

function useLive<T>(coll: string | Collection, key: string, load: (c: Collection) => Promise<T>, filter: Doc | null = null): Live<T> {
  const db = useContext(NdbContext)
  const name = typeof coll === 'string' ? coll : coll.name
  const last = useRef<{ name: string; live: LiveQuery<T> } | null>(null)

  // The key holds the body: a new object with the same content does not read again.
  const live = useMemo(() => {
    const c = typeof coll === 'string' ? db?.collection(coll) : coll

    if (!c) {
      throw new Error('ndb offline: a hook with a collection name needs an <NdbProvider db={db}> above it')
    }

    const prev = last.current?.name === name ? last.current.live.snapshot() : undefined

    return new LiveQuery(c, () => load(c), filter, prev)
  }, [db, name, key])

  useEffect(() => {
    last.current = { name, live }
  }, [name, live])

  return useSyncExternalStore(live.subscribe, live.snapshot, serverSnapshot)
}

export interface SearchState<R> {
  rows: R[]
  total: number
  next: string
  loading: boolean
  error: Error | null
}

/** useSearch runs a search body and gives its rows; they change when the collection changes. */
export function useSearch<R = Doc>(coll: string | Collection, body: SearchBody = {}): SearchState<R> {
  const live = useLive(coll, JSON.stringify(body), (c) => c.search<R>(body))

  return page(live)
}

/** useAggregate runs a pipeline; the rows change when the collection changes. */
export function useAggregate<R = Doc>(coll: string | Collection, pipeline: Doc[], opts: AggregateOptions = {}): SearchState<R> {
  const live = useLive(coll, JSON.stringify([pipeline, opts]), (c) => c.aggregate<R>(pipeline, opts))

  return page(live)
}

export interface DocState<R> {
  doc: R | null
  loading: boolean
  error: Error | null
}

/** useDoc gives one document by _id (null when there is none). */
export function useDoc<R = Doc>(coll: string | Collection, id: string): DocState<R> {
  const live = useLive(coll, id, (c) => c.get(id) as Promise<R | null>, { _id: id })

  return { doc: live.data ?? null, loading: live.loading, error: live.error }
}

function page<R>(live: Live<SearchResult<R>>): SearchState<R> {
  const data = live.data

  return { rows: data?.rows ?? [], total: data?.total ?? 0, next: data?.next ?? '', loading: live.loading, error: live.error }
}
