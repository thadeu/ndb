# M33 — Shell

Status: done · Depends on: M30 (one URL) · Docs: `docs/dev/clients/cli.md`, `docs/dev/clients/shell.md` (new), `docs/dev/http.md`

## Goal

An interactive client, like `psql`. You connect to a local or a remote
daemon and type commands:

    $ ndb shell tcp://:<token>@10.0.0.5:7070/billion
    ndb 1.x · tcp://***@10.0.0.5:7070 · db billion
    billion> \dt
    billion> find calls {"status": "done", "at": {"$gte": "now-1d"}} limit 5
    billion> count calls {"status": "open"}
    billion> \c default
    default> drop 'logs-2025-*'
    3 collections: logs-2025-10, logs-2025-11, logs-2025-12
    Type 3 to drop them: 3

The same commands run from a script: `ndb shell -c 'count calls {}'` or
`ndb shell < cmds.ndbsh`.

## Design

**Name.** `ndb shell`, a subcommand of the binary. No new binary or release
job. It uses the same `-url`, `NDB_URL`, `NDB_TOKEN`, `-config` and User-Agent
(`ndb-cli/<version>`) as the other commands.

**No URL in a pod.** With no URL, the shell takes the socket of the other
commands: on a server (root, or `/var/lib/ndb` exists) `/run/ndb/ndb.sock`,
else `~/.ndb/ndb.sock`. The socket needs no token. So in the pod of a daemon
this is all:

    vd exec ndb/<name> -- ndb shell        # voodu gives -it on a terminal
    docker exec -it <container> ndb shell

The image is distroless (no `/bin/sh`), but `exec` starts `ndb` directly.
Use `exec` (the running pod), not `run`: a new container has no daemon and
not the same socket. A daemon on another host needs the full URL with the
token (`tcp+tls://:<token>@host:7070/<db>`).

**The daemon owns meaning.** The shell only builds HTTP requests to
existing routes. It does not parse filters or pipelines. It reads one JSON
value per argument and sends it as is. A wrong filter gets the error of the
daemon.

**No new route.** Each command maps to one route:

| Command | Route |
|---|---|
| `\l` | `GET /_databases` |
| `\c <db>` | `GET /_databases` (to check the name), then the `Ndb-Database` header |
| `\dt [pattern]` | `GET /_collections` |
| `\d <coll>` | `GET /{coll}` |
| `find <coll> [query] [sort {..}] [limit n] [skip n]` | `POST /{coll}/_search` |
| `count <coll> [query]` | `POST /{coll}/_count` |
| `aggregate <coll> [pipeline]` | `POST /{coll}/_aggregate` |
| `get <coll> <_id>` | `GET /{coll}/_doc/{id}` |
| `insert <coll> {doc}` / `[docs]` | `POST /{coll}/_doc` / `POST /{coll}/_bulk` |
| `update <coll> <query> <update> [many] [upsert]` | `POST /{coll}/_update_by_query` |
| `delete <coll> <query> [many]` | `POST /{coll}/_delete_by_query` |
| `truncate <coll>` | `POST /{coll}/_truncate?confirm={coll}` |
| `drop <coll|pattern>...` | `DELETE /{coll}?confirm={coll}`, once per collection |
| `watch <coll> [query]` | `POST /{coll}/_watch` (long request; Ctrl-C stops it) |
| `stats [coll]` | `GET /_stats` / `GET /{coll}/_stats` |

A command that needs a route that does not exist goes to a later milestone.

**Line editor.** `golang.org/x/term` (already in `go.mod`, no CGO). It gives the
raw mode, a history and a tab-completion hook. It has no reverse search. If
reverse search is needed later, `github.com/peterh/liner` is pure Go too.

**Input.** One command per line. A line with open `{` or `[` continues on the
next line (prompt `...>`). The shell counts brackets and skips strings only.
`;` at the end of a line is allowed and ignored. Ctrl-C clears the line (or
stops a `watch`). Ctrl-D quits.

**Output.** On a terminal: a table (the printer of `ndb query`) when the rows
are flat, else pretty JSON. `\x` toggles table or JSON. `\json` prints raw
NDJSON. Piped output is always NDJSON, one row per line. Errors print
`error: <code>: <message>` (the daemon's answer).

**Completion.** Tab completes the commands, then the collection names (from
`GET /_collections`, cached per database, reloaded after `drop`/`insert` and by
`\refresh`), then the database names after `\c`.

**History.** `~/.ndb_history` (or `NDB_HISTORY`, empty = off), mode `0600`, 500
lines. It never keeps the answer to a confirm prompt.

**Security.**
- The token is never in the prompt, the banner, the history or an error:
  `tcp://***@host:port`, as in the other commands.
- `drop`, `truncate`, `delete ... many`, `update ... many` and a `delete` with an
  empty query ask you to type the name (or the count for many collections).
  `-yes` skips the question. In a script with no terminal and no `-yes`, the
  command fails.
- `-read-only` refuses `insert`, `update`, `delete`, `truncate`, `drop` before a
  request. It is a guard for people, not security; the token decides that.
- `\connect <URL>` inside the shell is not in scope; give the URL at start.

**Script mode.** `-c 'cmd'` (can repeat), `-f file`, or stdin that is not a
terminal. No prompt, no color, no history. Output is NDJSON. The script
stops at the first error with exit 1 (`-continue` keeps going). A `#` line is
a comment.

## Epics

### E33.1 — Connect and loop
- [x] Test: `ndb shell` with a test daemon on a unix socket prints the banner and quits on `\q` and on EOF.
- [x] Test: a `tcp://:<token>@host/db` URL sends the bearer token and `Ndb-Database`; the banner shows `***`.
- [x] Test: no URL takes the default socket of the other commands (`/run/ndb/ndb.sock` on a server); no token is asked.
- [x] Test: no daemon answers → exit 1 with the same message as `ndb query`.
- [x] Build `cmd/ndb/shell.go`: flags, reuse `apiclient.go` and `conn.go`, the read loop on `x/term`.

### E33.2 — Parser and multi-line
- [x] Test (table): a line splits into a verb, names and raw JSON values; open brackets continue; a string with `}` does not close; `;` is ignored.
- [x] Test: a JSON value that is not valid gives a client error with the column, and no request goes out.
- [x] Build the splitter (brackets and strings only; JSON is checked with `json.Valid`).

### E33.3 — Read commands
- [x] Test: `\l`, `\c`, `\dt`, `\d`, `find`, `count`, `aggregate`, `get` each send the route of the table, with the body as typed (golden requests).
- [x] Test: `\c missing` refuses and keeps the current database.
- [x] Test: output is a table on a terminal, NDJSON in a pipe, JSON after `\x`.
- [x] Build the commands and the output switch.

### E33.4 — Write commands and confirms
- [x] Test: `insert` with an object uses `_doc`, with an array uses `_bulk`.
- [x] Test: `drop c` asks for the name; a wrong answer sends nothing.
- [x] Test: `drop 'logs-*'` lists the matches, asks for the count, sends one `DELETE` each, and prints each result.
- [x] Test: `delete c {}` and `update ... many` ask; `-yes` does not.
- [x] Test: `-read-only` refuses every write verb with no request.
- [x] Test: in script mode with no `-yes`, a destructive command fails with exit 1.
- [x] Build the commands and one `confirm()` helper.

### E33.5 — Watch and stats
- [x] Test: `watch c` prints events as they come; Ctrl-C stops it and the prompt comes back; the shell does not `ack`.
- [x] Test: `stats` and `stats c` print the table of `ndb stats`.
- [x] Build both; reuse `stats.go`.

### E33.6 — Completion and history
- [x] Test: completion of a verb, a collection name, a database after `\c`; the cache reloads after `drop`.
- [x] Test: the history file is `0600`, keeps no confirm answers, and stays at 500 lines.
- [x] Build both.

### E33.7 — Script mode
- [x] Test: `-c` twice runs both in order; stdin runs line by line; `#` lines are skipped.
- [x] Test: the first error stops with exit 1; `-continue` goes on and exits 1 at the end.
- [x] Build it.

### E33.8 — Docs and smoke
- [x] `docs/dev/clients/shell.md`: commands, keys, output, security, script mode.
- [x] A row in `docs/dev/clients/cli.md`; a line in `docs-site/llms-agents.md`.
- [x] `test/smoke.sh`: `ndb shell -c 'count <coll> {}'`.

## Exit criteria
- Every epic test passes in `go test -short ./cmd/ndb/...`.
- `CGO_ENABLED=0 go build ./cmd/ndb` works for linux and darwin; no new dependency (or one pure-Go one, recorded here).
- A grep of the history file and the output for the token finds nothing.
- No change in `internal/server`; `docs/dev/http.md` has no new route.
- The golden compatibility test of M30 passes.
- `gofmt`, `go vet`, `make lint` are clean.

## Out of scope
- New routes, or a query language that the client parses.
- `\connect` to a new URL inside the shell; editing a document in `$EDITOR`.
- Streams commands (`/_streams`); later, with the same rules.
- A read-only token in the daemon (a separate milestone if needed).

## Notes
- `stats <coll>` filters the rows of `GET /_stats`, so it prints the table of `ndb stats`.
- No new dependency: `golang.org/x/term` only. x/term returns `io.EOF` for Ctrl-C too, so the shell reads the Ctrl-C byte itself.

## Open questions
- Reverse search (Ctrl-R) needs `peterh/liner`. Is `x/term` enough?
- `-read-only` is a client guard only. A guard in the daemon needs a read-only token.
