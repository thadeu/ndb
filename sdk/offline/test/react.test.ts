// @vitest-environment happy-dom

import { act, cleanup, render, screen } from '@testing-library/react'
import { createElement } from 'react'
import { afterEach, describe, expect, it } from 'vitest'
import { MemoryStore } from '../src/memory.js'
import { Ndb } from '../src/ndb.js'
import { NdbProvider, useAggregate, useDoc, useSearch } from '../src/react.js'

afterEach(cleanup)

function setup(): Ndb {
  return new Ndb('react-' + Math.random(), { store: new MemoryStore(), broadcast: false })
}

function Todos() {
  const { rows, total, loading } = useSearch<{ title: string }>('todos', { query: { done: false }, sort: { title: 1 }, count: true })

  if (loading) {
    return createElement('p', null, 'loading')
  }

  return createElement('p', null, total + ': ' + rows.map((r) => r.title).join(','))
}

function One(props: { id: string }) {
  const { doc, loading } = useDoc<{ title: string }>('todos', props.id)

  return createElement('p', null, loading ? 'loading' : (doc?.title ?? 'none'))
}

function Counts() {
  const { rows } = useAggregate<{ _id: boolean; n: number }>('todos', [{ $group: { _id: '$done', n: { $count: {} } } }, { $sort: { _id: 1 } }])

  return createElement('p', null, rows.map((r) => r._id + '=' + r.n).join(' '))
}

function app(db: Ndb, ...children: ReturnType<typeof createElement>[]) {
  return createElement(NdbProvider, { db }, ...children)
}

describe('react hooks', () => {
  it('reads, then reads again after each write', async () => {
    const db = setup()
    const todos = db.collection('todos', { indexes: ['done'] })

    await todos.insert([
      { _id: 'a', title: 'buy milk', done: false },
      { _id: 'b', title: 'call ana', done: true },
    ])

    render(app(db, createElement(Todos), createElement(One, { id: 'b' }), createElement(Counts)))

    expect(await screen.findByText('1: buy milk')).toBeTruthy()
    expect(await screen.findByText('call ana')).toBeTruthy()
    expect(await screen.findByText('false=1 true=1')).toBeTruthy()

    await act(async () => {
      await todos.insert({ _id: 'c', title: 'add tests', done: false })
      await todos.update('b', { $set: { title: 'call bia' } })
    })

    expect(await screen.findByText('2: add tests,buy milk')).toBeTruthy()
    expect(await screen.findByText('call bia')).toBeTruthy()
    expect(await screen.findByText('false=2 true=1')).toBeTruthy()

    await act(async () => {
      await todos.deleteBy({ done: false }, { many: true })
    })

    expect(await screen.findByText('0:')).toBeTruthy()
    expect(await screen.findByText('true=1')).toBeTruthy()
    await db.close()
  })

  it('gives null for a missing document', async () => {
    const db = setup()

    render(app(db, createElement(One, { id: 'nope' })))

    expect(await screen.findByText('none')).toBeTruthy()
    await db.close()
  })

  it('needs a provider for a collection name', () => {
    expect(() => render(createElement(Todos))).toThrow(/NdbProvider/)
  })
})
