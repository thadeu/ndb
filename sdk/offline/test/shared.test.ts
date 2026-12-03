/**
 * The shared cases of spec/cases, the ones the daemon and every SDK run,
 * against each store. A case in skip.json must fail (it.fails): when it
 * starts to pass, CI fails until it leaves the list, so the list only gets
 * shorter. Cases with "daemon": true test the daemon only (encryption,
 * databases) and do not run here.
 */

import { readFileSync, readdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { Ndb } from '../src/ndb.js'
import { NdbError } from '../src/errors.js'
import { dbName, stores } from './stores.js'

interface Step {
  op: string
  body: Record<string, unknown>
}

interface SharedCase {
  name: string
  collection: string
  daemon?: boolean
  setup: { catalog: Record<string, unknown>; writes: Step[] }
  request: Step
  expect: { ordered?: boolean; rows?: unknown[]; error?: string }
}

const casesDir = resolve(import.meta.dirname, '../../../spec/cases')
const skip = JSON.parse(readFileSync(resolve(import.meta.dirname, 'skip.json'), 'utf8')) as Record<string, string>

const cases = readdirSync(casesDir, { recursive: true, encoding: 'utf8' })
  .filter((f) => f.endsWith('.json'))
  .sort()
  .map((f) => [f, JSON.parse(readFileSync(join(casesDir, f), 'utf8')) as SharedCase] as const)
  .filter(([, c]) => !c.daemon)

function canonical(v: unknown): unknown {
  if (Array.isArray(v)) {
    return v.map(canonical)
  }

  if (v !== null && typeof v === 'object') {
    return Object.fromEntries(
      Object.entries(v)
        .sort(([a], [b]) => (a < b ? -1 : 1))
        .map(([k, x]) => [k, canonical(x)]),
    )
  }

  return v
}

function normalize(rows: unknown[], ordered: boolean): string[] {
  const out = rows.map((r) => JSON.stringify(canonical(r)))

  return ordered ? out : out.sort()
}

function defOf(catalog: Record<string, unknown>) {
  return {
    time: catalog.time as string | undefined,
    ttl: catalog.ttl as string | undefined,
    retention: catalog.retention as string | undefined,
    expiresField: catalog.expires_field as string | undefined,
    indexes: catalog.indexes as string[] | undefined,
    unique: catalog.unique as string[] | undefined,
  }
}

async function run(store: () => import('../src/store.js').Store, c: SharedCase): Promise<void> {
  const db = new Ndb(dbName(), { store: store(), broadcast: false })
  const coll = db.collection(c.collection, defOf(c.setup.catalog))

  try {
    for (const w of c.setup.writes) {
      expect(w.op).toBe('bulk')
      await coll.insert(w.body.docs as Record<string, unknown>[])
    }

    const call = () => (c.request.op === 'search' ? coll.search(c.request.body) : coll.aggregateBody(c.request.body))

    if (c.expect.error) {
      const err = await call().then(
        () => null,
        (e: unknown) => e,
      )

      expect(err).toBeInstanceOf(NdbError)
      expect((err as NdbError).code).toBe(c.expect.error)

      return
    }

    const got = await call()

    expect(normalize(got.rows, c.expect.ordered ?? false)).toEqual(normalize(c.expect.rows ?? [], c.expect.ordered ?? false))
  } finally {
    await db.close()
  }
}

it('finds the shared cases', () => {
  expect(cases.length).toBeGreaterThan(100)
})

it('lists in skip.json only cases that exist', () => {
  const names = cases.map(([f]) => f)

  expect(Object.keys(skip).filter((f) => !names.includes(f))).toEqual([])
})

describe.each(stores)('shared cases on %s', (_name, store) => {
  for (const [file, c] of cases) {
    const test = skip[file] ? it.fails : it

    test(file + ': ' + c.name, () => run(store, c))
  }
})
