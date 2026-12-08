import { Application } from '@hotwired/stimulus'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { getStore } from '@/index'
import { registerQs, turboNavigator } from '@/hotwire'

type Global = { Turbo?: unknown }

function fakeTurbo(drive = true) {
  const turbo = {
    visit: vi.fn(),
    session: { drive, history: { push: vi.fn() } },
  }

  ;(globalThis as Global).Turbo = turbo

  return turbo
}

const shallow = { history: 'replace', shallow: true, scroll: false, throttleMs: 0, clearOnDefault: true } as const

afterEach(() => {
  delete (globalThis as Global).Turbo
})

describe('turboNavigator', () => {
  beforeEach(() => history.replaceState(null, '', '/'))

  it('uses the history API when there is no Turbo', () => {
    turboNavigator().write('?a=1', shallow)

    expect(location.search).toBe('?a=1')
  })

  it('visits with Turbo when the write is not shallow', () => {
    const turbo = fakeTurbo()

    turboNavigator().write('?a=1', { ...shallow, shallow: false, history: 'push' })

    expect(turbo.visit).toHaveBeenCalledWith('http://localhost:3000/?a=1', { action: 'advance' })
  })

  it('pushes through Turbo history and replaces with the state kept', () => {
    const turbo = fakeTurbo()

    history.replaceState({ turbo: { restorationIdentifier: 'r1' } }, '', '/')
    turboNavigator().write('?a=1', { ...shallow, history: 'push' })

    expect(turbo.session.history.push).toHaveBeenCalledOnce()

    turboNavigator().write('?a=2', shallow)

    expect(location.search).toBe('?a=2')
    expect(history.state).toEqual({ turbo: { restorationIdentifier: 'r1' } })
  })

  it('does not visit with Turbo when Drive is off', () => {
    const turbo = fakeTurbo(false)

    turboNavigator().write('?a=3', shallow)

    expect(turbo.visit).not.toHaveBeenCalled()
    expect(location.search).toBe('?a=3')
  })
})

describe('QsController', () => {
  let app: Application

  beforeEach(async () => {
    history.replaceState(null, '', '/?q=hello&status=open&done=true')
    document.body.innerHTML = `
      <form data-controller="qs" data-qs-throttle-value="0">
        <input name="q" data-action="input->qs#update">
        <select name="status" data-action="change->qs#update">
          <option value="">all</option>
          <option value="open">open</option>
        </select>
        <input type="checkbox" name="done" data-action="change->qs#update">
        <button type="button" data-action="qs#clear">clear</button>
      </form>`

    app = Application.start()
    registerQs(app)
    await Promise.resolve()
  })

  afterEach(() => app.stop())

  const q = () => document.querySelector<HTMLInputElement>('input[name=q]')!
  const status = () => document.querySelector<HTMLSelectElement>('select')!
  const done = () => document.querySelector<HTMLInputElement>('input[name=done]')!

  it('fills the fields from the URL', () => {
    expect(q().value).toBe('hello')
    expect(status().value).toBe('open')
    expect(done().checked).toBe(true)
  })

  it('writes the URL when a field changes', async () => {
    q().value = 'ndb'
    q().dispatchEvent(new Event('input'))
    done().checked = false
    done().dispatchEvent(new Event('change'))
    getStore().flush()

    expect(location.search).toBe('?q=ndb&status=open')
  })

  it('clears every field', () => {
    document.querySelector<HTMLButtonElement>('button')!.click()
    getStore().flush()

    expect(location.search).toBe('')
    expect(q().value).toBe('')
    expect(status().value).toBe('')
  })

  it('fills the fields again on back', () => {
    history.replaceState(null, '', '/?q=back')
    window.dispatchEvent(new PopStateEvent('popstate'))

    expect(q().value).toBe('back')
    expect(done().checked).toBe(false)
  })
})
