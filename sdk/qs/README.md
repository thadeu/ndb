# @ndbcorp/qs

Type-safe state in the URL query string. One core, three ways to use it:

- **Plain JS** (a PWA with no framework): `import { queryState } from '@ndbcorp/qs'`
- **React**: `import { useQueryState } from '@ndbcorp/qs/react'`
- **Hotwire** (Rails, Stimulus, with or without Turbo): `import { registerQs } from '@ndbcorp/qs/hotwire'`

The URL keeps filters, search, pages, sort and tabs. A refresh keeps them, and you can send
them in a link. The API follows [nuqs](https://nuqs.dev), but it does not need React.

Status: in development. Not published yet.

## Table of Contents

- [Install](#install)
- [How it works](#how-it-works)
- [Plain JS](#plain-js)
  - [queryState](#querystate)
  - [queryStates](#querystates)
- [React](#react)
  - [useQueryState](#usequerystate)
  - [useQueryStates](#usequerystates)
  - [Server rendering](#server-rendering)
- [Hotwire](#hotwire)
  - [Set up](#set-up)
  - [The qs controller](#the-qs-controller)
  - [Turbo on, Turbo off, no Turbo](#turbo-on-turbo-off-no-turbo)
  - [Read the values in Rails](#read-the-values-in-rails)
- [Parsers](#parsers)
  - [Defaults](#defaults)
  - [Your own parser](#your-own-parser)
- [Options](#options)
- [Links: createSerializer](#links-createserializer)
- [Server: createLoader](#server-createloader)
- [The store](#the-store)
- [Development](#development)

## Install

```bash
pnpm add @ndbcorp/qs
```

`react` (for `/react`) and `@hotwired/stimulus` (for `/hotwire`) are optional peer
dependencies. Install only the one you use. Turbo is never imported: the Hotwire adapter looks
for `window.Turbo` when it writes.

## How it works

1. A **parser** turns the text in the URL into a typed value, and back
   (`parseAsInteger`: `"2"` ↔ `2`).
2. A **set** changes the value at once (each `get` and each listener sees it), and writes the
   URL a short time later. All sets in the same window (`throttleMs`, 50 ms) become **one** URL
   change.
3. The page has **one store**. It follows Back and Forward (`popstate`) and, with Turbo,
   `turbo:load`. All adapters use it, so a React hook, a plain JS state and a Stimulus
   controller on the same page see the same values.

The URL stays readable: `?tags=a,b&at=10:00&q=two+words`.

## Plain JS

### queryState

One key of the URL as a typed value.

```ts
import { parseAsInteger, queryState } from '@ndbcorp/qs'

const page = queryState('page', parseAsInteger.withDefault(1))

page.get()                 // 1 when the URL has no page
await page.set(2)          // ?page=2
await page.set((p) => p + 1)
await page.set(null)       // removes page

const off = page.subscribe((value) => render(value))

off()
```

With no parser, the value is a string or `null`: `queryState('q')`.

`set` returns a promise. It resolves with the new `URLSearchParams` after the URL write.

### queryStates

Many keys as one object. A `set` writes all of them in one URL change. Keys that are not in
the map stay in the URL.

```ts
import { parseAsArrayOf, parseAsInteger, parseAsString, parseAsStringLiteral, queryStates } from '@ndbcorp/qs'

const filters = queryStates({
  q: parseAsString.withDefault(''),
  page: parseAsInteger.withDefault(1),
  sort: parseAsStringLiteral(['asc', 'desc'] as const),
  tags: parseAsArrayOf(parseAsString).withDefault([]),
})

filters.get()                          // { q: '', page: 1, sort: null, tags: [] }
await filters.set({ q: 'ndb', page: 1 })
await filters.set((prev) => ({ page: prev.page + 1 }))
await filters.set(null)                // removes every key of the map

filters.subscribe((values) => renderList(values))
```

A subscriber runs only when one of its keys changes.

## React

### useQueryState

`useState`, but the value lives in the URL.

```tsx
import { parseAsInteger } from '@ndbcorp/qs'
import { useQueryState } from '@ndbcorp/qs/react'

function Pager() {
  const [page, setPage] = useQueryState('page', parseAsInteger.withDefault(1))

  return <button onClick={() => setPage((p) => p + 1)}>Page {page}</button>
}
```

No provider is necessary. The hook uses `useSyncExternalStore` on the shared store.

### useQueryStates

```tsx
const [filters, setFilters] = useQueryStates({
  q: parseAsString.withDefault(''),
  page: parseAsInteger.withDefault(1),
})

setFilters({ q: event.target.value, page: 1 })
```

### Server rendering

On the server, the hooks give the default values (or `null`). The browser reads the URL when
it hydrates. To render the real values on the server, read them with
[createLoader](#server-createloader) and give them as props.

## Hotwire

### Set up

```js
// app/javascript/controllers/index.js
import { application } from './application'
import { registerQs } from '@ndbcorp/qs/hotwire'

registerQs(application)
```

`registerQs` registers the `qs` controller and gives the shared store the Turbo-aware
navigator. Use another name with `registerQs(application, 'filters')`.

With importmap: `bin/importmap pin @ndbcorp/qs`.

### The qs controller

Each field in the controller element is one key of the URL: its `data-qs-key`, or else its
`name`. The controller fills the fields from the URL on connect, on Back/Forward, and on
`turbo:load`.

```erb
<%= form_with url: orders_path, method: :get,
      data: { controller: 'qs', qs_shallow_value: false } do |f| %>
  <%= f.search_field :q, data: { action: 'input->qs#update' } %>

  <%= f.select :status, [['All', ''], ['Open', 'open'], ['Paid', 'paid']], {},
        data: { action: 'change->qs#update' } %>

  <%= f.check_box :late, { data: { action: 'change->qs#update' } }, 'true', nil %>

  <button type="button" data-action="qs#clear">Clear</button>
<% end %>
```

| Field | Value in the URL |
|---|---|
| text, search, number, date, textarea | the text; empty removes the key |
| select | the value; empty removes the key |
| select multiple | the values, joined with `,` |
| checkbox | its `value` (or `true`) when checked; unchecked removes the key |
| radio | the value of the checked radio |

| Action | What it does |
|---|---|
| `qs#update` | writes the key of this field |
| `qs#clear` | removes the keys of all fields |

| Value | Default | What it does |
|---|---|---|
| `data-qs-shallow-value` | `true` | `false`: the server renders the page again (see below) |
| `data-qs-history-value` | `replace` | `push`: each change adds a history entry |
| `data-qs-throttle-value` | `50` | the minimum ms between two URL writes; use `300` for a search field |

The controller writes only the URL. Other controllers and scripts read the same values with
`queryState` from `@ndbcorp/qs`.

### Turbo on, Turbo off, no Turbo

The adapter looks for `window.Turbo` at each write:

| Case | `shallow: true` (only the URL) | `shallow: false` (the server renders) |
|---|---|---|
| Turbo Drive on | `replaceState` that keeps `history.state.turbo`; `push` goes through Turbo history | `Turbo.visit(url, { action })` |
| Turbo loaded, Drive off | `history.pushState` / `replaceState` | full page load |
| No Turbo (Stimulus only) | `history.pushState` / `replaceState` | full page load |

`action` is `advance` for `history: 'push'` and `replace` for `history: 'replace'`.
Use `shallow: false` when Rails must filter the list. Use `shallow: true` when the page
filters on the client.

### Read the values in Rails

The URL is a normal query string, so Rails reads it with `params`:

```ruby
def index
  @orders = Order.all
  @orders = @orders.where(status: params[:status]) if params[:status].present?
  @orders = @orders.where('number ILIKE ?', "%#{params[:q]}%") if params[:q].present?
  @orders = @orders.page(params.fetch(:page, 1).to_i)
end
```

The text formats: an array is `a,b,c` (`params[:tags].split(',')`), a date is
`2026-12-08`, a date-time is ISO 8601, a boolean is `true` or `false`.

## Parsers

| Parser | Type | In the URL |
|---|---|---|
| `parseAsString` | `string` | `hello` |
| `parseAsInteger` | `number` | `42` (`4.2` and `x` are `null`) |
| `parseAsFloat` | `number` | `1.5` |
| `parseAsBoolean` | `boolean` | `true`, `false` |
| `parseAsIsoDateTime` | `Date` | `2026-12-08T10:00:00.000Z` |
| `parseAsIsoDate` | `Date` (midnight UTC) | `2026-12-08` |
| `parseAsTimestamp` | `Date` | `1796724000000` (ms) |
| `parseAsStringLiteral(['asc', 'desc'] as const)` | `'asc' \| 'desc'` | `asc` |
| `parseAsNumberLiteral([10, 25, 50] as const)` | `10 \| 25 \| 50` | `25` |
| `parseAsArrayOf(parser, ',')` | `T[]` | `a,b,c` |
| `parseAsJson(validate?)` | `T` | `{"x":1}` (encoded) |

A value that the parser cannot read is `null` (or the default). It never throws.

`parseAsJson` takes an optional `validate(value)` that returns the value, or `null` when the
shape is wrong. Use it with a schema library: `parseAsJson((v) => schema.safeParse(v).data ?? null)`.

### Defaults

`.withDefault(value)` removes `null` from the type. The value is the default when the key is
missing or bad. When you set the default, the key goes out of the URL
(`clearOnDefault`, on by default).

```ts
const page = queryState('page', parseAsInteger.withDefault(1))

await page.set(1)   // the URL has no page
```

`.withOptions({...})` puts [options](#options) on the parser. You can chain both.

### Your own parser

```ts
import { createParser } from '@ndbcorp/qs'

const parseAsCents = createParser<number>({
  parse: (text) => (/^\d+\.\d{2}$/.test(text) ? Math.round(Number(text) * 100) : null),
  serialize: (cents) => (cents / 100).toFixed(2),
  eq: (a, b) => a === b,
})
```

`parse` returns `null` for bad text. `eq` is optional (the default is `===`); give it for
objects, so `clearOnDefault` can find the default.

## Options

Give options on the parser, on the state, or on one `set`. The last one wins.

```ts
parseAsInteger.withOptions({ history: 'push' })
queryState('q', parseAsString, { throttleMs: 300 })
page.set(2, { shallow: false })
```

| Option | Default | What it does |
|---|---|---|
| `history` | `'replace'` | `'push'` adds a history entry, so Back goes to the old value |
| `shallow` | `true` | `false` loads the page again (full load, or `Turbo.visit` with Hotwire) |
| `scroll` | `false` | `true` scrolls to the top after the write |
| `throttleMs` | `50` | the minimum time between two URL writes |
| `clearOnDefault` | `true` | removes the key when the value equals the default |

When sets of the same window have different options, the stronger one wins: `push` over
`replace`, `shallow: false` over `true`, the longest `throttleMs`.

## Links: createSerializer

Make links with the same parsers.

```ts
import { createSerializer, parseAsInteger, parseAsString } from '@ndbcorp/qs'

const link = createSerializer({
  q: parseAsString,
  page: parseAsInteger.withDefault(1),
})

link({ q: 'ndb', page: 2 })              // '?q=ndb&page=2'
link({ page: 1 })                        // '' (the default is not written)
link('/orders?x=1#top', { page: 3 })     // '/orders?x=1&page=3#top'
link('/orders?page=4', { page: null })   // '/orders'
```

With a base, only the keys you give change. The base can be a string, a `URL` or
`URLSearchParams`.

## Server: createLoader

Read the values anywhere, with the same parsers and defaults as the client.

```ts
import { createLoader, parseAsInteger, parseAsString } from '@ndbcorp/qs'

const loadFilters = createLoader({
  q: parseAsString.withDefault(''),
  page: parseAsInteger.withDefault(1),
})

loadFilters('https://app.test/orders?page=2')   // { q: '', page: 2 }
loadFilters(request)                            // a Request (Hono, Bun, workers)
loadFilters(await props.searchParams)           // the searchParams record of Next.js
loadFilters(new URLSearchParams('q=x'))
```

Put the parser map in one shared file and use it in the loader, the serializer and the hooks.

## The store

Most apps do not need this part.

```ts
import { createStore, getStore, setNavigator } from '@ndbcorp/qs'

getStore().get('page')         // the raw text
getStore().set({ page: '2' })  // raw write
getStore().flush()             // write the URL now, not after the throttle
```

- `getStore()` is the shared store of the page (one store, also when the ESM and CJS builds
  are both loaded).
- `createStore(navigator)` makes a separate store. Give it to a state with
  `{ store }`, for example in tests.
- `setNavigator(navigator)` replaces how the shared store reads and writes the URL.
  `registerQs` uses it for Turbo. A navigator has `read()`, `write(search, options)` and
  `subscribe(onChange)`.

## Development

```bash
cd sdk/qs
pnpm install
pnpm test && pnpm lint && pnpm typecheck && pnpm build
```

| Path | What |
|---|---|
| `src/core/` | parsers, options, the store, serializer, loader |
| `src/vanilla/` | `queryState`, `queryStates` |
| `src/index.ts` | the root export: core + vanilla |
| `src/react.ts` | `@ndbcorp/qs/react` |
| `src/hotwire.ts` | `@ndbcorp/qs/hotwire` |

## License

MIT
