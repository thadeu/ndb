# P4 — Answer envelope: the page data in the body

Asked 2026-12-07, after the page limits (`limit` 100 by default, `max_limit` 10 000) and the
capped count (`"count": N`, `X-Ndb-Total-Relation`). OpenSearch answers a search with one object
(`took`, `hits.total.value` and `relation`, `hits.hits`); ndb answers the rows and puts the page
data in headers. The data is all there; only clients that cannot read headers miss it.

## Who needs it

- No-code and low-code tools (n8n, Zapier, Make, Retool, Apps Script): many read only the body,
  so they cannot page (`X-Ndb-Next`) or show a total.
- Debugging: `curl ... | jq .total` instead of `curl -i` and a header.
- People who come from OpenSearch or Elasticsearch: the shape is close, not the same.

Not the SDKs: they read the headers and NDJSON, and keep doing it. Not the browser: CORS already
exposes the `X-Ndb-*` headers (`internal/server/guard.go` `corsExpose`).

## Shape

Opt-in, so nothing changes for the clients of today:

- `"envelope": true` in the body of `_search` and `_aggregate`, or
  `Accept: application/vnd.ndb+json`.
- JSON only. NDJSON keeps one row per line and the headers (an envelope breaks the streaming).
- The headers are still sent.

```json
{
  "took_ms": 5,
  "total": { "value": 10000, "relation": "gte" },
  "next": "eyJz...",
  "plan": "index:status",
  "examined": 10234,
  "explain": { "segments_read": 3, "collections": 2, "...": 0 },
  "rows": [ { "_id": "2", "name": "Mechanical Keyboard" } ]
}
```

- `total` only with `count` (`true` or a number); `explain` only with `"explain": true`; `next`
  absent on the last page.
- `_aggregate`: `rows` are the output rows (the groups); `total` is the number of groups (free,
  always `eq`); `examined` is the documents the stages read, so a client sees that the values
  come from every document.
- `_coll` stays in each row of a pattern (no `_index` per row). No `_score`, `max_score`,
  `_shards` or `timed_out`: ndb has no relevance score, the explain covers the shards, and a
  timeout is an error, never a partial answer.

## Cost

The format only: the same read, the same values (they are known before the body, as the headers
are sent first). The rows are written inside `"rows": [...]` while they stream, as the JSON array
is today.

## Work

1. Server: `internal/server` writes the envelope in the row writer of `_search` and `_aggregate`
   (both formats share it); `envelope` is a top key of `query.Parse` and `agg.Parse` (not
   passed to the collection), and `Accept: application/vnd.ndb+json` sets it. Test first: a
   search, a capped count, a pattern, an aggregate, an error (errors keep `{"error": ...}`).
2. Docs: `docs/dev/http.md` (Answers), `docs/dev/http/queries.md`, `docs/dev/query.md` (Page
   size), `docs-site/llms-agents.md`, CHANGELOG.
3. SDKs: no change. The TS SDK may use it in the browser only if a header is not exposed; today
   none is missing.
