import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  browserNavigator,
  createLoader,
  createSerializer,
  createStore,
  getStore,
  parseAsArrayOf,
  parseAsInteger,
  parseAsString,
  parseAsStringLiteral,
  queryState,
  queryStates,
  setNavigator,
} from '@/index'

import { testStore } from './helpers'

afterEach(() => {
  vi.useRealTimers()
})

describe('store', () => {
  it('shows a set at once and writes the URL once per window', async () => {
    const { store, writes } = testStore('/list')

    store.set({ a: '1' })
    const done = store.set({ b: '2' }, { history: 'push' })

    expect(store.get('a')).toBe('1')
    expect(writes).toHaveLength(0)

    const search = await done

    expect(search.toString()).toBe('a=1&b=2')
    expect(writes).toEqual([{ search: '?a=1&b=2', history: 'push', shallow: true }])
    expect(location.pathname + location.search).toBe('/list?a=1&b=2')
  })

  it('waits for the throttle window between writes', async () => {
    vi.useFakeTimers()

    const { store, writes } = testStore()

    store.set({ q: 'a' }, { throttleMs: 200 })
    vi.advanceTimersByTime(0)
    store.set({ q: 'ab' }, { throttleMs: 200 })
    vi.advanceTimersByTime(100)

    expect(writes.map((w) => w.search)).toEqual(['?q=a'])

    vi.advanceTimersByTime(100)

    expect(writes.map((w) => w.search)).toEqual(['?q=a', '?q=ab'])
  })

  it('follows the URL on back and forward', () => {
    const { store, back } = testStore('/?a=1')
    const seen: Array<string | null> = []
    const off = store.subscribe(() => seen.push(store.get('a')))

    back('/?a=2')

    expect(store.get('a')).toBe('2')
    expect(seen).toEqual(['2'])
    off()
  })

  it('keeps readable characters in the URL', async () => {
    const { store } = testStore()

    await store.set({ tags: 'a,b', at: '10:00', q: 'two words' })

    expect(location.search).toBe('?tags=a,b&at=10:00&q=two+words')
  })

  it('keeps history.state and pushes with the browser navigator', async () => {
    history.replaceState({ turbo: { restorationIdentifier: 'r1' } }, '', '/')

    const store = createStore(browserNavigator())
    const before = history.length

    await store.set({ page: '2' }, { history: 'push' })

    expect(location.search).toBe('?page=2')
    expect(history.state).toEqual({ turbo: { restorationIdentifier: 'r1' } })
    expect(history.length).toBe(before + 1)
  })

  it('has one shared store per page', () => {
    const first = getStore()

    expect(getStore()).toBe(first)
    expect(setNavigator(browserNavigator())).toBe(getStore())
    expect(getStore()).not.toBe(first)
  })
})

describe('queryState', () => {
  it('reads and writes a typed value', async () => {
    const { store } = testStore('/?page=3')
    const page = queryState('page', parseAsInteger.withDefault(1), { store })

    expect(page.get()).toBe(3)

    await page.set((p) => p + 1)

    expect(location.search).toBe('?page=4')

    await page.set(1)

    expect(location.search).toBe('')
    expect(page.get()).toBe(1)
  })

  it('keeps the default in the URL when clearOnDefault is off', async () => {
    const { store } = testStore()
    const page = queryState('page', parseAsInteger.withDefault(1), { store, clearOnDefault: false })

    await page.set(1)

    expect(location.search).toBe('?page=1')
  })

  it('uses a string parser when there is none', async () => {
    const { store } = testStore('/?q=hi')
    const q = queryState('q', undefined, { store })

    expect(q.get()).toBe('hi')

    await q.set(null)

    expect(q.get()).toBeNull()
  })

  it('calls subscribers only when its key changes', async () => {
    const { store } = testStore()
    const q = queryState('q', parseAsString, { store })
    const seen: Array<string | null> = []
    const off = q.subscribe((value) => seen.push(value))

    store.set({ other: '1' })
    q.set('x')
    await store.set({ q: 'x' })

    expect(seen).toEqual(['x'])
    off()
  })
})

describe('queryStates', () => {
  const map = {
    q: parseAsString.withDefault(''),
    page: parseAsInteger.withDefault(1),
    sort: parseAsStringLiteral(['asc', 'desc'] as const),
    tags: parseAsArrayOf(parseAsString).withDefault([]),
  }

  it('reads and writes many keys in one URL change', async () => {
    const { store, writes } = testStore('/?page=2&x=keep')
    const filters = queryStates(map, { store })

    expect(filters.get()).toEqual({ q: '', page: 2, sort: null, tags: [] })

    await filters.set({ q: 'ndb', page: 1, tags: ['a', 'b'] })

    expect(writes).toHaveLength(1)
    expect(location.search).toBe('?x=keep&q=ndb&tags=a,b')
  })

  it('clears every key with null', async () => {
    const { store } = testStore('/?q=a&page=3&x=keep')

    await queryStates(map, { store }).set(null)

    expect(location.search).toBe('?x=keep')
  })

  it('uses the options of the parsers', async () => {
    const { store, writes } = testStore()
    const pushed = { page: parseAsInteger.withOptions({ history: 'push' }) }

    await queryStates(pushed, { store }).set({ page: 2 })

    expect(writes[0]?.history).toBe('push')
  })
})

describe('serializer and loader', () => {
  const map = {
    q: parseAsString,
    page: parseAsInteger.withDefault(1),
  }

  it('makes links', () => {
    const link = createSerializer(map)

    expect(link({ q: 'a b', page: 2 })).toBe('?q=a+b&page=2')
    expect(link({ page: 1 })).toBe('')
    expect(link('/list?x=1&page=4#top', { page: null })).toBe('/list?x=1#top')
    expect(link('/list', { page: 2 })).toBe('/list?page=2')
    expect(link('/list#top', { q: 'a' })).toBe('/list?q=a#top')
    expect(link('?page=4', { q: 'a' })).toBe('?page=4&q=a')
    expect(link(new URL('https://a.test/p?q=z'), { page: 3 })).toBe('https://a.test/p?q=z&page=3')
  })

  it('reads values on the server', () => {
    const load = createLoader(map)

    expect(load('https://a.test/?q=hi&page=2')).toEqual({ q: 'hi', page: 2 })
    expect(load('?page=x')).toEqual({ q: null, page: 1 })
    expect(load({ q: ['a', 'b'], page: undefined })).toEqual({ q: 'a', page: 1 })
    expect(load(new Request('https://a.test/?page=9'))).toEqual({ q: null, page: 9 })
  })
})
