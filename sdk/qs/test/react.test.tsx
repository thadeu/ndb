import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { parseAsInteger, parseAsString } from '@/index'
import { useQueryState, useQueryStates } from '@/react'

import { testStore } from './helpers'

afterEach(cleanup)

describe('react', () => {
  it('useQueryState reads and writes the URL', async () => {
    const { store } = testStore('/?page=2')

    function Pager() {
      const [page, setPage] = useQueryState('page', parseAsInteger.withDefault(1), { store })

      return <button onClick={() => setPage((p) => p + 1)}>page {page}</button>
    }

    render(<Pager />)

    expect(screen.getByRole('button').textContent).toBe('page 2')

    await act(async () => {
      screen.getByRole('button').click()
      store.flush()
    })

    expect(screen.getByRole('button').textContent).toBe('page 3')
    expect(location.search).toBe('?page=3')
  })

  it('renders again on back and forward', () => {
    const { store, back } = testStore('/?q=a')

    function Search() {
      const [q] = useQueryState('q', parseAsString, { store })

      return <p>{q ?? 'none'}</p>
    }

    render(<Search />)

    act(() => back('/'))

    expect(screen.getByText('none')).toBeTruthy()
  })

  it('useQueryStates writes many keys at once', async () => {
    const { store, writes } = testStore()

    function Filters() {
      const [values, setValues] = useQueryStates({ q: parseAsString.withDefault(''), page: parseAsInteger.withDefault(1) }, { store })

      return <button onClick={() => setValues({ q: 'ndb', page: 2 })}>{values.q}:{values.page}</button>
    }

    render(<Filters />)

    await act(async () => {
      screen.getByRole('button').click()
      store.flush()
    })

    expect(screen.getByRole('button').textContent).toBe('ndb:2')
    expect(writes).toHaveLength(1)
    expect(location.search).toBe('?q=ndb&page=2')
  })
})
