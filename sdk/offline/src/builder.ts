/**
 * Query is a search built step by step, with the names of the TypeScript
 * client of the daemon (@thadeu/ndb): query, not, or, sort, limit, skip,
 * page, after, fields, then all, first, last, count or each. It only builds
 * the body of Collection.search. Each step gives a new Query.
 *
 *   const open = await todos.query({ done: false }).sort({ at: -1 }).limit(20)
 *   const newest = await todos.query({ done: false }).sort({ at: -1 }).first()
 *
 *   for await (const todo of todos.query({ done: false }).each()) { ... }
 */

import type { Collection, SearchBody } from './collection.js'
import type { Doc } from './value.js'

type Sort = Record<string, 1 | -1>

interface State {
  clauses: Doc[]
  fields?: string[]
  sort?: Sort
  limit?: number
  skip?: number
  after?: string
}

export class Query<R = Doc> implements PromiseLike<R[]> {
  /** The cursor of the next page, after all(); "" on the last page. */
  nextCursor = ''

  constructor(
    private readonly coll: Collection,
    private readonly state: State = { clauses: [] },
  ) {}

  /** Adds conditions, ANDed with the ones already there. */
  query(filter: Doc): Query<R> {
    return this.with({ clauses: [...this.state.clauses, filter] })
  }

  not(filter: Doc): Query<R> {
    return this.with({ clauses: [...this.state.clauses, { $not: filter }] })
  }

  or(...filters: Doc[]): Query<R> {
    return this.with({ clauses: [...this.state.clauses, { $or: filters }] })
  }

  sort(spec: Sort): Query<R> {
    return this.with({ sort: { ...this.state.sort, ...spec } })
  }

  limit(n: number): Query<R> {
    return this.with({ limit: n })
  }

  skip(n: number): Query<R> {
    return this.with({ skip: n })
  }

  page(n: number, size: number): Query<R> {
    return this.with({ skip: (n - 1) * size, limit: size })
  }

  after(token: string): Query<R> {
    return this.with({ after: token })
  }

  fields(...names: string[]): Query<R> {
    return this.with({ fields: names })
  }

  then<A = R[], B = never>(
    onfulfilled?: ((value: R[]) => A | PromiseLike<A>) | null,
    onrejected?: ((reason: unknown) => B | PromiseLike<B>) | null,
  ): Promise<A | B> {
    return this.all().then(onfulfilled, onrejected)
  }

  /** The rows of one search: one page with limit, every row without it. */
  async all(): Promise<R[]> {
    const res = await this.coll.search<R>(this.body())

    this.nextCursor = res.next

    return res.rows
  }

  async first(): Promise<R | null> {
    const res = await this.coll.search<R>({ ...this.body(), limit: 1 })

    return res.rows[0] ?? null
  }

  /**
   * The last row: the end of the order of first(). The sort is turned
   * around and the search gives one row. With no sort, the order is _id (a
   * UUIDv7 _id is time ordered). With limit, skip or after, it is the last
   * row of that window, so the window is read whole.
   */
  async last(): Promise<R | null> {
    const { sort, limit, skip, after } = this.state

    if (limit !== undefined || skip !== undefined || after !== undefined) {
      const rows = await this.all()

      return rows[rows.length - 1] ?? null
    }

    const reversed: Sort = {}

    for (const [field, dir] of Object.entries(sort ?? { _id: 1 })) {
      reversed[field] = dir === 1 ? -1 : 1
    }

    const res = await this.coll.search<R>({ ...this.body(), sort: reversed, limit: 1 })

    return res.rows[0] ?? null
  }

  /** How many documents match. limit, skip and sort do not change it. */
  count(): Promise<number> {
    return this.coll.count(this.where())
  }

  /** Every row, following the cursor page by page (limit is the page size). */
  async *each(): AsyncGenerator<R> {
    let body = this.body()

    for (;;) {
      const res = await this.coll.search<R>(body)

      yield* res.rows

      if (!res.next) {
        return
      }

      body = { ...body, after: res.next, skip: undefined }
    }
  }

  private body(): SearchBody {
    const { fields, sort, limit, skip, after } = this.state
    const body: SearchBody = { query: this.where(), versions: true }

    if (fields) {
      body.fields = fields
    }

    if (sort) {
      body.sort = sort
    }

    if (limit !== undefined) {
      body.limit = limit
    }

    if (skip !== undefined) {
      body.skip = skip
    }

    if (after !== undefined) {
      body.after = after
    }

    return body
  }

  /** The clauses as one filter: merged, or $and when two have the same key. */
  private where(): Doc {
    const merged: Doc = {}

    for (const clause of this.state.clauses) {
      for (const key of Object.keys(clause)) {
        if (key in merged) {
          return { $and: this.state.clauses }
        }

        merged[key] = clause[key]
      }
    }

    return merged
  }

  private with(patch: Partial<State>): Query<R> {
    return new Query<R>(this.coll, { ...this.state, ...patch })
  }
}
