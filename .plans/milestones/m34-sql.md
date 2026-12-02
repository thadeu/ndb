# M34 — SQL in the shell

Status: not started · Release: minor (`tag(minor):`) · Depends on: M33 (shell) · Docs: `docs/dev/clients/shell.md`, `docs-site/llms-agents.md`

## Goal

A small SQL in `ndb shell`. The shell translates it to the JSON of the
routes of today and sends it. Who knows SQL can read data with no new
syntax to learn:

    billion> \sql
    billion (sql)> select call_id, status from calls
    ...> where status = 'done' and at >= 'now-1d'
    ...> order by at desc limit 5;
    billion (sql)> select status, count(*) from production.logs-2026-* group by status;
    billion (sql)> \explain select * from calls where status in ('open', 'busy')
    POST /calls/_search {"query":{"status":{"$in":["open","busy"]}}}
    billion (sql)> \sql
    billion>

## Scope

- **Only the shell (`cmd/ndb`).** The daemon, the HTTP API, the SDKs (Go,
  Ruby, Rails, TS), `spec/cases` and the devtools of Ndb Cloud do not change:
  they keep JSON only.
- **No SQL in the daemon.** The daemon owns meaning: the shell sends the same
  JSON as the commands of today, and the daemon checks it. "No SQL" in
  `CLAUDE.md` stays true for the daemon.
- If SQL is useful, a later milestone can decide to use the same translator
  in the devtools. Not a second copy.

## Design

**Mode.** `\sql` toggles SQL mode (prompt `<db> (sql)>`). `-sql` starts in it,
also with `-c` and `-f`. In SQL mode, a line that starts with `\` is still a
meta command (`\l`, `\c`, `\dt`, `\q`). `select` is already an alias of
`find` (M33), so SQL is never guessed from the first word: only the mode
turns it on.

**End of a statement.** A statement ends with `;` or with an empty line.
Lines go on with the `...>` prompt. Strings are `'...'` (`''` is a quote).
Identifiers with `-` or `*` (collection names, patterns) need no quotes.
`"field.sub"` quotes a field name.

**FROM.** `<coll>`, `<pattern-*>` or `<db>.<coll|pattern>`. Database and
collection names have no `.` (`[a-z0-9_-]`), so the first `.` always splits
them. `<db>.` sets `Ndb-Database` for this statement only; the database of
the session does not change. Two dots or a name that is not valid: a
client error, no request.

**Translation.**

| SQL | Route and JSON |
|---|---|
| `select *` / `select a, b` | `POST /{c}/_search`, `fields: ["a","b"]` |
| `where` | `query` |
| `=`, `!=` / `<>`, `<`, `<=`, `>`, `>=` | value, `$ne`, `$lt`, `$lte`, `$gt`, `$gte` |
| `in (...)`, `not in (...)` | `$in`, `$nin` |
| `between a and b` | `$gte` + `$lte` |
| `like 'ab%'` / `ilike` | `$regex` (anchored; `%` → `.*`, `_` → `.`; `ilike` adds `i`) |
| `is null`, `is not null` | `$exists: false`, `$exists: true` |
| `and`, `or`, `not`, `( )` | `$and`, `$or`, `$nor` / `$not` |
| `'now-7d/d'` | sent as is: date math is the daemon's |
| `order by a desc, b` | `sort: {"a":-1,"b":1}` |
| `limit n offset m` | `limit`, `skip` |
| `select count(*) from c where ...` | `POST /{c}/_count` |
| `group by` + `count(*)`, `sum`, `avg`, `min`, `max` | `POST /{c}/_aggregate`: `$match`, `$group`, `$sort`, `$limit` |
| `update c set a = 1 where ...` | `POST /{c}/_update_by_query` with `$set` (many) |
| `delete from c where ...` | `POST /{c}/_delete_by_query` (many) |
| `insert into c (a, b) values (1, 'x'), ...` | `_doc` / `_bulk` |

Values: numbers, `'strings'`, `true`, `false`, `null`. A JSON value is
allowed after an operator (`tags = ["a"]`).

**Not supported, with a clear error** (no half translation): `join`, a
subquery, `union`, `having`, `distinct`, a function in `where`, an
expression in `select` (`a + 1`), `as` (later, if asked), `create`,
`alter`, `drop table` (use `drop` of the shell).

**Safety.** The writes use the guards of M33: `update` and `delete` ask
for a confirm (`-yes` skips it), a `delete` with no `where` asks for the
name, and `-read-only` refuses `update`, `delete` and `insert` before a
request.

**Explain.** `\explain <sql>` prints the route and the JSON and sends
nothing. It is also how people learn the JSON DSL.

**Parser.** Written by hand: a lexer and a recursive descent parser for the
subset above (precedence: `not` > `and` > `or`). No new dependency.
Errors give the column: `error: sql: column 23: want a value after '>='`.

## Epics

### E34.1 — Lexer and parser
- [ ] Test (table): tokens of strings with `''`, numbers, names with `-` and `*`, `"quoted.fields"`, operators, keywords in any case.
- [ ] Test (table): SQL → JSON for each row of the translation table (select, where, order, limit, count, group by).
- [ ] Test: precedence of `not`, `and`, `or` and parentheses.
- [ ] Test: each "not supported" form gives its error with the column; no request goes out.
- [ ] Build `cmd/ndb/sql.go` (lexer, parser, translation to a route + body).

### E34.2 — FROM with a database
- [ ] Test: `from production.logs-2026-*` sends `Ndb-Database: production` and the pattern; the session database does not change.
- [ ] Test: `a.b.c`, `Bad.coll` and an empty name give a client error.

### E34.3 — The mode in the shell
- [ ] Test: `\sql` toggles the mode and the prompt; meta commands still work in it.
- [ ] Test: a statement on many lines ends at `;` or an empty line.
- [ ] Test: `-sql -c '...'` and `-sql -f file` run in script mode (NDJSON output, exit 1 at the first error).
- [ ] Test: `\explain` prints the route and the body and sends no request.
- [ ] Test: tab completion after `from` gives the collections (and `<db>.` the collections of that database).

### E34.4 — Writes
- [ ] Test: `update` and `delete` ask the confirm of M33; `-yes` skips it; `-read-only` refuses before a request.
- [ ] Test: `insert ... values` with one row sends `_doc`, with many rows `_bulk`.

### E34.5 — Docs
- [ ] `docs/dev/clients/shell.md`: a "SQL mode" section with:
  - **Examples:** turn the mode on and off (`\sql`, `-sql`), select with `where`, `order by` and `limit`, `count(*)`, `group by`, `from <db>.<pattern>`, `\explain`, a script with `-sql -f`, and `update` / `delete` with the confirm.
  - **The translation table** (SQL → route and JSON).
  - **Limitations:** no `join`, subquery, `union`, `having`, `distinct`, `as`, expressions or functions in `where`; no SQL in the API, the SDKs or the devtools; no transactions (each statement is one request); `like` is a regex scan that does not use an index; results are the JSON documents, not SQL rows (fields can be missing or nested).
  - **Dangers:** `update` and `delete` change **every** document that matches (there is no `limit` on writes); a `delete` or `update` with no `where` changes the whole collection; a pattern in `from` (`logs-*`) writes to many collections; `<db>.` writes to another database than the one in the prompt; `-yes` in a script skips every confirm. Advice: run `\explain` first, use `-read-only` to look at production, and run `count(*)` with the same `where` before a write.
- [ ] `docs-site/llms-agents.md`: one line: SQL is only in the shell; the API is JSON.

## Release

A minor release (new feature, no change to the API): when the epics are done, a commit
`tag(minor): sql mode in ndb shell` on `main` starts it (see `CLAUDE.md`).

## Open questions

- `select a as b`: rename in the output only, in the shell? Later, if asked.
- The devtools of Ndb Cloud: same translator (Go to WASM, or a route in ndb-ui)? Not in this milestone.
