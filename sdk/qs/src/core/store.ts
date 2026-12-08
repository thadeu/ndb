import { mergeOptions, resolveOptions, type Options, type ResolvedOptions } from './options'
import { renderSearch } from './search'

// The navigator reads and writes the real URL. Adapters (Hotwire) give their own.
export interface Navigator {
  read: () => URLSearchParams
  write: (search: string, options: ResolvedOptions) => void
  subscribe: (onChange: () => void) => () => void
}

export interface Store {
  get: (key: string) => string | null
  search: () => URLSearchParams
  set: (updates: Record<string, string | null>, options?: Options) => Promise<URLSearchParams>
  subscribe: (listener: () => void) => () => void
  sync: () => void
  flush: () => void
}

export function urlWith(search: string): URL {
  const url = new URL(location.href)

  url.search = search

  return url
}

export function browserNavigator(): Navigator {
  return {
    read: () => new URLSearchParams(typeof location === 'undefined' ? '' : location.search),

    write: (search, options) => {
      if (typeof location === 'undefined') {
        return
      }

      const url = urlWith(search)

      if (!options.shallow) {
        if (options.history === 'push') {
          location.assign(url.href)
        } else {
          location.replace(url.href)
        }

        return
      }

      // Keep history.state: Turbo and routers save their own data there.
      if (options.history === 'push') {
        history.pushState(history.state, '', url.href)
      } else {
        history.replaceState(history.state, '', url.href)
      }

      if (options.scroll) {
        window.scrollTo(0, 0)
      }
    },

    subscribe: (onChange) => {
      if (typeof window === 'undefined') {
        return () => {}
      }

      window.addEventListener('popstate', onChange)

      return () => window.removeEventListener('popstate', onChange)
    },
  }
}

// A set changes the values at once (get sees them) and writes the URL later, one write per
// throttle window. All sets of that window become one write.
export function createStore(navigator: Navigator = browserNavigator()): Store {
  const listeners = new Set<() => void>()
  const queue = new Map<string, string | null>()

  let current = navigator.read()
  let pending: ResolvedOptions | null = null
  let timer: ReturnType<typeof setTimeout> | undefined
  let lastFlush = 0
  let waiting: Array<(search: URLSearchParams) => void> = []
  let detach: (() => void) | undefined

  function emit() {
    for (const listener of [...listeners]) {
      listener()
    }
  }

  // With no listener, nothing follows the URL, so read it again.
  function fresh() {
    if (!listeners.size && !pending) {
      current = navigator.read()
    }
  }

  function schedule() {
    if (timer !== undefined) {
      return
    }

    const wait = Math.max(0, lastFlush + (pending?.throttleMs ?? 0) - Date.now())

    timer = setTimeout(flush, wait)
  }

  function flush() {
    if (timer !== undefined) {
      clearTimeout(timer)
      timer = undefined
    }

    if (!pending) {
      return
    }

    const options = pending

    pending = null
    queue.clear()
    lastFlush = Date.now()

    navigator.write(renderSearch(current), options)

    const done = waiting
    const snapshot = new URLSearchParams(current)

    waiting = []
    done.forEach((resolve) => resolve(snapshot))
  }

  function sync() {
    const next = navigator.read()

    apply(next, queue)
    current = next
    emit()
  }

  return {
    get: (key) => {
      fresh()

      return current.get(key)
    },

    search: () => {
      fresh()

      return new URLSearchParams(current)
    },

    set: (updates, options) => {
      fresh()

      const entries = new Map(Object.entries(updates))

      apply(current, entries)
      entries.forEach((value, key) => queue.set(key, value))
      pending = mergeOptions(pending, resolveOptions(options))
      emit()

      return new Promise((resolve) => {
        waiting.push(resolve)
        schedule()
      })
    },

    subscribe: (listener) => {
      listeners.add(listener)

      if (listeners.size === 1) {
        current = navigator.read()
        apply(current, queue)
        detach = navigator.subscribe(sync)
      }

      return () => {
        listeners.delete(listener)

        if (!listeners.size) {
          detach?.()
          detach = undefined
        }
      }
    },

    sync,
    flush,
  }
}

function apply(params: URLSearchParams, updates: Map<string, string | null>) {
  updates.forEach((value, key) => {
    if (value === null) {
      params.delete(key)
    } else {
      params.set(key, value)
    }
  })
}

// One store per page, also when the ESM and the CJS builds are both loaded.
const KEY = Symbol.for('@ndbcorp/qs/store')

type Holder = { [KEY]?: Store }

export function getStore(): Store {
  const holder = globalThis as Holder

  return (holder[KEY] ??= createStore())
}

// Puts a new store with this navigator in place of the shared one.
export function setNavigator(navigator: Navigator): Store {
  const store = createStore(navigator)

  ;(globalThis as Holder)[KEY] = store

  return store
}
