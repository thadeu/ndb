import { Controller, type Application } from '@hotwired/stimulus'

import type { ResolvedOptions } from './core/options'
import { browserNavigator, getStore, setNavigator, urlWith, type Navigator } from './core/store'

interface TurboLike {
  visit: (location: string, options: { action: 'advance' | 'replace' }) => void
  session?: {
    drive?: boolean
    history?: { push: (location: URL) => void }
  }
}

function turbo(): TurboLike | undefined {
  return (globalThis as { Turbo?: TurboLike }).Turbo
}

function driveOn(): boolean {
  const current = turbo()

  return Boolean(current) && current?.session?.drive !== false
}

// Works with Turbo Drive on, with Turbo Drive off, and with no Turbo: it looks for
// window.Turbo at each write and falls back to the plain history API.
export function turboNavigator(): Navigator {
  const base = browserNavigator()

  return {
    read: base.read,

    write: (search: string, options: ResolvedOptions) => {
      const current = turbo()

      if (!current || !driveOn()) {
        base.write(search, options)

        return
      }

      const url = urlWith(search)

      if (!options.shallow) {
        current.visit(url.href, { action: options.history === 'push' ? 'advance' : 'replace' })

        return
      }

      // A push through Turbo gives the entry a restoration id, so Back works.
      if (options.history === 'push' && current.session?.history?.push) {
        current.session.history.push(url)
      } else {
        base.write(search, { ...options, history: 'replace' })
      }

      if (options.scroll) {
        window.scrollTo(0, 0)
      }
    },

    subscribe: (onChange) => {
      const off = base.subscribe(onChange)

      document.addEventListener('turbo:load', onChange)

      return () => {
        off()
        document.removeEventListener('turbo:load', onChange)
      }
    },
  }
}

type Field = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement

const FIELDS = '[data-qs-key], input[name], select[name], textarea[name]'
const SKIP = new Set(['submit', 'button', 'reset', 'file', 'password', 'image'])

// data-controller="qs" on a form or any element. Each field inside it is one key of the URL
// (its data-qs-key, or else its name). data-action="input->qs#update" writes the URL.
export class QsController extends Controller<HTMLElement> {
  static values = {
    shallow: { type: Boolean, default: true },
    history: { type: String, default: 'replace' },
    throttle: { type: Number, default: 50 },
  }

  declare readonly shallowValue: boolean
  declare readonly historyValue: string
  declare readonly throttleValue: number

  private off?: () => void

  connect() {
    this.fill()
    this.off = getStore().subscribe(() => this.fill())
  }

  disconnect() {
    this.off?.()
    this.off = undefined
  }

  update(event: Event) {
    const field = event.currentTarget as Field
    const key = keyOf(field)

    if (!key) {
      return
    }

    getStore().set({ [key]: valueOf(field, this.fields()) }, this.options())
  }

  clear() {
    const updates: Record<string, null> = {}

    for (const field of this.fields()) {
      const key = keyOf(field)

      if (key) {
        updates[key] = null
      }
    }

    getStore().set(updates, this.options())
  }

  private options() {
    return {
      shallow: this.shallowValue,
      history: this.historyValue === 'push' ? ('push' as const) : ('replace' as const),
      throttleMs: this.throttleValue,
    }
  }

  private fields(): Field[] {
    return [...this.element.querySelectorAll<Field>(FIELDS)].filter((field) => !SKIP.has(field.type))
  }

  private fill() {
    const store = getStore()

    for (const field of this.fields()) {
      const key = keyOf(field)

      if (key) {
        fillField(field, store.get(key))
      }
    }
  }
}

function keyOf(field: Field): string {
  return field.dataset.qsKey || field.name
}

function valueOf(field: Field, all: Field[]): string | null {
  if (field instanceof HTMLInputElement && field.type === 'checkbox') {
    return checkboxValue(field)
  }

  if (field instanceof HTMLInputElement && field.type === 'radio') {
    const checked = all.find((other) => other instanceof HTMLInputElement && other.type === 'radio' && keyOf(other) === keyOf(field) && other.checked)

    return checked ? checked.value : null
  }

  if (field instanceof HTMLSelectElement && field.multiple) {
    const selected = [...field.selectedOptions].map((option) => option.value)

    return selected.length ? selected.join(',') : null
  }

  return field.value === '' ? null : field.value
}

function checkboxValue(field: HTMLInputElement): string | null {
  if (!field.checked) {
    return null
  }

  return field.value && field.value !== 'on' ? field.value : 'true'
}

function fillField(field: Field, raw: string | null) {
  if (field instanceof HTMLInputElement && field.type === 'checkbox') {
    field.checked = raw !== null && (raw === 'true' || raw === field.value)

    return
  }

  if (field instanceof HTMLInputElement && field.type === 'radio') {
    field.checked = raw === field.value

    return
  }

  if (field instanceof HTMLSelectElement && field.multiple) {
    const values = new Set(raw ? raw.split(',') : [])

    for (const option of field.options) {
      option.selected = values.has(option.value)
    }

    return
  }

  // Do not move the cursor of the field the user types in.
  if (field === document.activeElement && field.value === (raw ?? '')) {
    return
  }

  field.value = raw ?? ''
}

// Uses the Turbo-aware navigator for the shared store and registers the controller.
export function registerQs(application: Application, name = 'qs') {
  setNavigator(turboNavigator())
  application.register(name, QsController)
}
