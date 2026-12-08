import { createStore, type Navigator } from '@/index'

// A store over the real happy-dom location, with every write recorded.
export function testStore(path = '/') {
  history.replaceState(null, '', path)

  const writes: Array<{ search: string, history: string, shallow: boolean }> = []
  const listeners = new Set<() => void>()

  const navigator: Navigator = {
    read: () => new URLSearchParams(location.search),
    write: (search, options) => {
      writes.push({ search, history: options.history, shallow: options.shallow })

      const url = new URL(location.href)

      url.search = search
      history.replaceState(null, '', url.href)
    },
    subscribe: (onChange) => {
      listeners.add(onChange)

      return () => listeners.delete(onChange)
    },
  }

  const store = createStore(navigator)

  return { store, writes, back: (to: string) => {
    history.replaceState(null, '', to)
    listeners.forEach((listener) => listener())
  } }
}
