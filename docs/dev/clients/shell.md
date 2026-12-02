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

New to it, or from SQL? [Shell examples](shell-examples.md) has examples of each command, with the SQL that does the same. You can also type a small SQL in [SQL mode](#sql-mode) (`\sql`).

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

Other meta commands: `\x` switches between a table and pretty JSON, `\json` prints raw NDJSON, `\refresh` reloads the names for tab completion, `\sql` turns [SQL mode](#sql-mode) on and off, `\explain <sql>` prints the request of a SQL statement, `\?` prints the help, `\q` quits.

`watch` reads the changes from now, as the consumer `ndb-shell`. It never sends `_ack`.

## SQL mode

`\sql` turns on a small SQL. The shell translates each statement to the JSON of the routes above and sends it. The daemon has no SQL: it gets the same requests as from `find`, `count`, `aggregate`, `update`, `delete` and `insert`, and it checks them. SQL is only in the shell. The HTTP API, the SDKs and the devtools of Ndb Cloud use JSON.

```
billion> \sql
sql mode: on (end a statement with ; or an empty line; \sql to leave)
billion (sql)> select call_id, status from calls
...> where status = 'done' and at >= 'now-1d'
...> order by at desc limit 5;
billion (sql)> select count(*) from calls where status in ('open', 'busy');
billion (sql)> select status, count(*), avg(duration) from calls
...> where at >= 'now-7d/d' group by status order by count(*) desc;
billion (sql)> select * from production.logs-2026-* where level = 'error' limit 20;
billion (sql)> \explain select * from calls where caller like '5511%';
POST /calls/_search
{"query":{"caller":{"$regex":"^5511"}}}
billion (sql)> \sql
sql mode: off
billion>
```

- `\sql` turns the mode on and off. `-sql` starts the shell in it, also with `-c` and `-f`.
- A statement ends with `;` or with an empty line. The lines between show the `...>` prompt.
- Meta commands (`\l`, `\c`, `\dt`, `\q`) work in SQL mode.
- `\explain <sql>` prints the route and the JSON body, and sends nothing. It works in both modes. Use it to learn the JSON of the API.
- Tab completes `select`, `update`, `delete`, `insert`, then a collection after `from`, `into` and `update`. After `<db>.` it completes the collections of that database.

### Names and values

- `from <coll>` uses the database of the session (the prompt). `from <db>.<coll>` uses `<db>` for this statement only: the prompt does not change. Names have no `.`, so the first `.` always splits the database and the collection.
- A collection pattern (`logs-2026-*`) needs no quotes. Each row has a `_coll` field.
- Strings are `'text'` (`''` is a quote). A field with a dot path is `a.b` or `"a.b"`.
- Values: numbers, `'strings'`, `true`, `false`, `null`, and a JSON value (`tags = ["a"]`).
- Date math (`'now-7d/d'`) is a string: the daemon reads it, as in a JSON query.
- Key words are not case-sensitive (`SELECT` = `select`). Names are.

### Translation

| SQL | Route and JSON |
|---|---|
| `select * from c` / `select a, b from c` | `POST /c/_search`; `fields: ["a","b"]` |
| `where` | `query` |
| `a = 1`, `!=` or `<>`, `<`, `<=`, `>`, `>=` | `{"a":1}`, `$ne`, `$lt`, `$lte`, `$gt`, `$gte` |
| `in (...)`, `not in (...)` | `$in`, `$nin` |
| `between x and y` | `$gte` and `$lte` |
| `like 'ab%'`, `ilike` | `$regex` (`%` = `.*`, `_` = one character, anchored; `ilike` adds `$options: "i"`) |
| `is null`, `is not null` | `$exists: false`, `$exists: true` |
| `and`, `or`, `not`, `( )` | `$and`, `$or`, `$not` (`not` > `and` > `or`) |
| `order by a desc, b` | `sort: {"a":-1,"b":1}` |
| `limit n offset m` | `limit`, `skip` |
| `select count(*) from c where ...` | `POST /c/_count` |
| `group by` with `count(*)`, `sum(f)`, `avg(f)`, `min(f)`, `max(f)` | `POST /c/_aggregate`: `$match`, `$group`, `$sort`, `$skip`, `$limit` |
| `update c set a = 1, b = 'x' where ...` | `POST /c/_update_by_query`: `$set`, `many: true` |
| `delete from c where ...` | `POST /c/_delete_by_query`: `many: true` |
| `insert into c (a, b) values (1, 'x')` | `POST /c/_doc`; more rows: `POST /c/_bulk` |

After `group by`, the group value is in `_id` (one field), or in `_id.<field>` (many fields). An aggregate is named `count`, `sum_<field>`, `avg_<field>`, `min_<field>` or `max_<field>`. `order by` takes a group field or an aggregate of the select (`order by count(*) desc`).

### Limitations

- No `join`, subquery, `union`, `having`, `distinct`, `as`, `case`, or `create`/`alter`/`drop table`. Use `lookup` in a JSON `find` for related documents, and leave SQL mode for `drop` and `truncate`.
- No functions or math in `where` or `select` (`lower(a)`, `a + 1`). Only `count(*)`, `sum`, `avg`, `min` and `max`, with `group by` (`count(*)` also alone).
- A field is compared with a value, not with another field (`a = b` is an error).
- No transactions: each statement is one request.
- `like` is a regex. Only a fixed start (`'ab%'`) can use an index. `'%ab'`, `ilike` and `not like` read every document.
- The result is the JSON documents, not SQL rows: a field can be missing, nested or an array.- `is null` means "the field is missing". `a = null` matches only an explicit `null`.
- A collection pattern only reads. An `update`, `delete` or `insert` on `logs-*` gets `pattern_read_only`.
- An error that the shell finds sends nothing: `error: client: sql: column 17: join is not supported`.

### Dangers

SQL writes look small, but they change many documents:

- **`update` and `delete` change every document that matches**, not one. They send `many: true`, and there is no `limit` on a write. The shell asks you to type the collection name first. `-yes` skips that question, also in a script.
- **A wrong `where` is a big write.** `where status = 'done' or id = 'a'` matches all `done` documents. Check the precedence: `and` binds before `or`, so add `( )`.
- **`<db>.` writes in another database** than the one in the prompt. `delete from production.calls where ...` deletes in `production`, also when the prompt shows `staging`.
- **No undo.** A deleted document is gone. Only a [backup or PITR](../pitr.md) brings it back.

The daemon refuses some writes: an empty filter (`delete from calls`, `empty_filter`), a filter on no index (`unindexed_many`), and a pattern (`pattern_read_only`). Do not trust only these guards: a filter on an indexed field can still match all documents.

Before a write:

1. Run `select count(*) from <coll> where <the same where>` and check the number.
2. Run `\explain <the write>` and read the JSON.
3. To only look at production data, start the shell with `-read-only`: it refuses `update`, `delete` and `insert` before a request.

### Scripts

```
$ ndb shell -sql -c "select count(*) from calls where status = 'open'"
{"count":1234}

$ ndb shell -sql -read-only -f report.sql
```

With `-c`, each `-c` is one statement. In a file or stdin, end each statement with `;` or an empty line. `update` and `delete` in a script need `-yes`.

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
- In [SQL mode](#sql-mode), `update` and `delete` always ask, because they change every match.
- `-read-only` refuses `insert`, `update`, `delete`, `truncate` and `drop` (also in SQL) before a request. It is a guard for people, not security: the token decides what a client can do.

## Script mode

`-c 'cmd'` (repeat it), `-f file`, or a stdin that is not a terminal runs a script. There is no prompt, no color and no history, and the output is NDJSON. A `#` line is a comment. The script stops at the first error with exit 1. `-continue` goes on and exits 1 at the end.

```
$ ndb shell -c 'count calls {}'
{"count":1234}

$ ndb shell -yes < cleanup.ndbsh
```
