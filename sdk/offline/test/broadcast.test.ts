import { expect, it, vi } from 'vitest'
import { MemoryStore } from '../src/memory.js'
import { Ndb } from '../src/ndb.js'

it('tells the other tabs of the same database about a change', async () => {
  const name = 'tabs-' + Math.random()
  const tab1 = new Ndb(name, { store: new MemoryStore() })
  const tab2 = new Ndb(name, { store: new MemoryStore() })
  const other = new Ndb(name + '-other', { store: new MemoryStore() })
  const seen = vi.fn()
  const notSeen = vi.fn()

  await tab2.collection('todos').count()
  await other.collection('todos').count()
  tab2.collection('todos').watch(null, seen)
  other.collection('todos').watch(null, notSeen)

  await tab1.collection('todos').insert({ _id: 't1' })

  await vi.waitFor(() => expect(seen).toHaveBeenCalledTimes(1))
  expect(seen.mock.calls[0]![0]).toMatchObject({ op: 'insert', coll: 'todos', _id: 't1' })
  expect(notSeen).not.toHaveBeenCalled()

  await Promise.all([tab1.close(), tab2.close(), other.close()])
})
