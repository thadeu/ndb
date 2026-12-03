import { describe, expect, it } from 'vitest'
import Ndb from '../src/index.js'

describe('the package', () => {
  it('exports Ndb as the default', () => {
    const db = new Ndb('my-app')

    expect(db.name).toBe('my-app')
  })

  it('refuses a name that is empty', () => {
    expect(() => new Ndb('')).toThrow(/name/)
  })
})
