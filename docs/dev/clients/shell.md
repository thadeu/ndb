# Shell

`ndb shell` is an interactive client, like `psql`. It connects to a local or a remote daemon. You type commands, and it sends them to the [HTTP API](../http.md). It has no route of its own and does not parse filters: each JSON value goes to the daemon as you typed it, and a wrong filter gets the error of the daemon.

```
$ ndb shell tcp://:<token>@10.0.0.5:7070/billion
ndb 1.x · tcp://***@10.0.0.5:7070/billion · db billion
type \? for help, \q to quit
billion> \dt
billion> find calls {"status": "done", "at": {"$gte": "now-1d"}} limit 5
billion> count calls {"status": "open"}
billion> \c default
default> drop 'logs-2025-*'
3 collections: logs-2025-10, logs-2025-11, logs-2025-12
Type 3 to drop them: 3
```

New to it, or from SQL? [Shell examples](shell-examples.md) has examples of each command, with the SQL that does the same.

## Connect

`ndb shell [URL]`. The URL is the same as for the other [CLI](cli.md#connect-and-flags) commands: `unix:///path`, `tcp://[:<token>@]host:port[/<db>]`, `tcp+tls://...` or `https://...`. You can also use `-url`, `NDB_URL`, `NDB_TOKEN` and `-config`.

With no URL, the shell uses the socket of the other commands: the `listen.unix` socket of `ndb.yml`. On a server (root, or `/var/lib/ndb` exists) this is `/run/ndb/ndb.sock`, else `~/.ndb/ndb.sock`. The socket needs no token. So in the container or pod of a daemon, this is all:

```
vd exec ndb/<name> -- ndb shell
docker exec -it <container> ndb shell
```

Use `exec` (the running container), not `run`: a new container has no daemon. A daemon on another host needs the full URL with the token.

When no daemon answers, the shell stops with exit 1 and the message of `ndb query`.

## Commands

One command per line. A JSON value starts with `{` or `[` and ends at its closing bracket. A name can be in quotes (`'logs-*'`). A `;` at the end is ignored.

| Command | Route |
|---|---|
| `\l` | `GET /_databases` |
| `\c <db>` | `GET /_databases` (to check the name), then the `Ndb-Database` header |
| `\dt [pattern]` | `GET /_collections` |
| `\d <coll>` | `GET /{coll}` |
| `find <coll> [query] [sort {..}] [limit n] [skip n]` | `POST /{coll}/_search` |
| `select <coll> ...` | the same as `find` |
| `count <coll> [query]` | `POST /{coll}/_count` |
| `aggregate <coll> [pipeline]` | `POST /{coll}/_aggregate` |
| `get <coll> <_id>` | `GET /{coll}/_doc/{id}` |
| `insert <coll> {doc}` / `[docs]` | `POST /{coll}/_doc` / `POST /{coll}/_bulk` |
| `update <coll> <query> <update> [many] [upsert]` | `POST /{coll}/_update_by_query` |
| `delete <coll> <query> [many]` | `POST /{coll}/_delete_by_query` |
| `truncate <coll>` | `POST /{coll}/_truncate?confirm={coll}` |
| `drop <coll\|pattern>...` | `DELETE /{coll}?confirm={coll}`, once per collection |
| `watch <coll> [query]` | `POST /{coll}/_watch` (Ctrl-C stops it) |
| `stats [coll]` | `GET /_stats` (with a name, only its row) |

Other meta commands: `\x` switches between a table and pretty JSON, `\json` prints raw NDJSON, `\refresh` reloads the names for tab completion, `\?` prints the help, `\q` quits.

`watch` reads the changes from now, as the consumer `ndb-shell`. It never sends `_ack`.

## Keys

- **Enter** runs the line. A line with an open `{` or `[` goes on on the next line (prompt `...>`). Only brackets and strings count.
- **Tab** completes the commands, then the collection names, then the databases after `\c`. The names are kept per database. `insert`, `drop` and `\refresh` load them again.
- **Up and Down** move in the history.
- **Ctrl-C** clears the line, or stops a `watch`. **Ctrl-D** quits.

There is no reverse search (Ctrl-R).

## Output

On a terminal, rows come as the table of `ndb query`, and other answers as pretty JSON. `\x` changes the rows to pretty JSON. `\json` (or `-json` at start) prints NDJSON. Piped output is always NDJSON, one row per line.

An error prints `error: <code>: <message>`, the answer of the daemon. An error that the shell finds before it sends a request prints `error: client: <message>`, with the column of a bad JSON value.

## History

The history is in `~/.ndb_history`, or in the file of `NDB_HISTORY` (an empty value turns it off). The file has mode `0600` and keeps the last 500 lines. It never keeps the answer to a confirm question.

## Security

- The token is never in the prompt, the banner, the history or an error: you see `tcp://***@host:port`.
- `drop`, `truncate`, `delete ... many`, `update ... many` and a `delete` with an empty query ask you to type the collection name. For more than one collection, type the count. A wrong answer sends nothing.
- `-yes` skips the questions. With no terminal and no `-yes`, these commands fail.
- `-read-only` refuses `insert`, `update`, `delete`, `truncate` and `drop` before a request. It is a guard for people, not security: the token decides what a client can do.

## Script mode

`-c 'cmd'` (repeat it), `-f file`, or a stdin that is not a terminal runs a script. There is no prompt, no color and no history, and the output is NDJSON. A `#` line is a comment. The script stops at the first error with exit 1. `-continue` goes on and exits 1 at the end.

```
$ ndb shell -c 'count calls {}'
{"count":1234}

$ ndb shell -yes < cleanup.ndbsh
```
