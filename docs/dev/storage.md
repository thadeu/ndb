# Storage

## Layout

```
<data_dir>/
  LOCK                          flock: one daemon per data dir
  catalog.bolt                  collection definitions
  cursors.bolt                  watch consumer positions
  blobs/                        large values, content-addressed (sha256)
  collections/
    <name>/
      000001.ndjson ...         WAL (engine mode), see wal.md
      segments/                 Parquet segments and their key files (derived)
        000007.parquet          the rows
        000007.ids              id → row (sorted, with a bloom filter)
        000007.k.<hex field>    an index field: key → row
        000007.u.<hex field>    a unique field: value → id
      meta.bolt                 checkpoint, segment list, live bits, file cursors (derived)
      quarantine/<name>.ndjson  lines that could not be applied (direct mode)
    <name>~new/                 a truncate in progress (finished or removed at start)
  trash/                        dirs of truncated and dropped collections, deleted in the background
  _databases/                   only when the daemon has other databases (databases.md)
    <name>/                     one database: the same layout, from catalog.bolt to trash/
    .<name>-<time>/             a dropped database, deleted in the background
```

Look at it with `ls`; do not edit it by hand while the daemon runs.

## Write modes

**Engine mode.** Only ndb writes, through the [WAL](wal.md). One writer per collection gives serializable writes; an update by filter with `_v` gives optimistic concurrency.

**Direct mode.** The apps append to their own files, ndb only reads them. Rules for the apps:

1. One writer per file (for example `calls-<host>-<pid>.ndjson`).
2. One line per `write()`, ending with `\n`.
3. An update or delete is a new line. The last line for an `_id` wins. `{"_id": "...", "_deleted": true}` removes a document. A line without `_id` is a document that is never updated, and the `/{_id}` routes cannot reach it. `{"_batch":[...]}` is all or nothing.
4. Rotation is fine. Do not truncate a file that is in use.

ndb finds files by the glob, with fsnotify and a 5 s poll (bind mounts and overlays can miss events). It keeps a cursor per file (inode, offset, fingerprint of the first KiB) and reads only up to the last `\n`.

A direct collection is disk first, like an engine one: its rows are sealed to segments, and each checkpoint saves the cursor of every file with them. After a restart the tailer goes on from the cursors of the last checkpoint, not from offset 0; the few lines after them are read again, which changes nothing because the last line of an `_id` wins. While the memtable is full the tailer waits for a seal, so a large backlog does not grow the memory.

## Segments and compaction

The recent rows live in memory (the memtable). They are sealed to an immutable Parquet segment when the memtable of a collection reaches its share of `write_buffer` (32 MiB for the whole daemon, the largest memtable goes first) or 10 minutes since the last seal. Segments hold per-row-group min/max (zone maps), so queries skip what cannot match; for the time field the min and max are the instants, read once per segment, so a time range skips the groups outside it. A count whose only condition is an equality on an index counts the index hits without reading the rows, and a segment wholly inside the `retention` is read without checking the time of each row. DuckDB, Spark and pandas can read them. When 4 or more small segments are adjacent, compaction merges them (at most 512k rows at a time), and drops old versions, tombstones, expired rows and rows past `retention`. A segment whose rows are mostly replaced is rewritten alone. A seal can run while a compaction builds its segment.

The seals, compactions, WAL truncation and TTL sweeps of every collection run from one scheduler, not from a timer per collection. Each job has a deadline: a write gives the seal one (when the memtable turns 10 minutes old, or now when it passed its size), a seal gives the compaction one, and a job with nothing left to do gives none. A collection that is not written costs no CPU: 1 000 idle collections use 0 ms of CPU in 10 s (`ndb bench -idle`). Work that comes with time and not with writes (segments past `retention`, WAL files a reader still holds) is checked once a minute, only for the collections that have it.

**A compaction waits for a bulk load.** A seal and a compaction share the CPU, and a write waits for the seal when the memtable is full. So while the writes fill the memtable faster than it seals (a seal for size, or a write that waited, in the last 5 seconds), the compaction does not start: the small segments wait, up to 16 of them, and are merged when the writes calm down. With 16 small segments the compaction runs beside the writes, so a read has a limit of segments to look at. At the rate of an app (tens of inserts a second) the memtable seals by age and nothing changes. A merge takes 4 small segments at a time, also when more wait.

**A write waits when the seals are behind.** Under its seal size a memtable takes a write at once. Over it, the writes pass one at a time, in the order they came, and each one is slowed by the time the last seals needed for its bytes, more as the memtable fills: the writes come down to the speed of the seals. At twice the seal size they stop until a seal ends. So a bulk load that is faster than the disk gets slower requests, not a daemon that runs out of memory, and no request waits much longer than the others. `ndb_write_wait_seconds` counts these waits, and a wait of 1 s or more is a `WARN` line in the log (`a write waited for room in the memtable`).

**A seal and a compaction decode each document once.** The documents of a collection mostly have one shape. A seal writes its segment with the columns of the last segment, and a compaction of segments with the same columns writes those columns: neither reads every document first to find the columns, and one decode of a document gives its columns and its index keys. A document that does not fit (a new field, a value of another kind, a value too large for a column) makes that seal find the columns as before, and so do the next seals of the collection until it is opened again. The file is the same in both ways.

An engine collection with no call for `idle_close` (default 10 minutes) sleeps: it seals its memtable and closes its WAL file, `meta.bolt` and segments, so it holds no open file and no disk reserve. The next call opens it again (under a millisecond for a small collection). `_stats` and the metrics answer from what it held when it slept, and the daily PITR check opens it only if it was written since its newest snapshot. A collection with a `_watch` consumer stays open; direct collections never sleep. 1 000 collections and 365 daily partitions at rest: no open file, 0 ms of CPU (`ndb bench -idle`).

## Memory

ndb keeps data on disk; memory has a fixed size, whatever the number of documents, collections or partitions:

| In memory | Size |
|---|---|
| memtables (rows not sealed yet) | `write_buffer`, 32 MiB; over its seal size a memtable slows the writes, and at twice that size they wait for a seal |
| per sealed row: a live bit, a share of the bloom filter and of the sparse index of its ids | about 20–40 bytes |
| decoded pages (about 32 KiB each) of the `_raw` column of the segments being read, shared by every query | at most 32 MiB |
| the plan of one compaction | a few MB |

The `_raw` column (the exact documents) is written in pages of about 32 KiB, compressed with Snappy. A get reads one page, not the whole row group: on 1 vCPU, one get by `_id` with a cold cache went from 179 µs to 16 µs. The segment is about 18% larger. Segments of older versions are read as before.

A sealed document is not in a map: a lookup by `_id` asks the memtable, then the key files of the segments from the newest. One bitmap per segment marks the rows that are still the current version of their document; a scan reads only those, and a `_count` with no conditions adds whole row groups from the bits. The bits are saved with each checkpoint, and the WAL tail clears them again after a crash.

`memory_limit` (default 70% of the memory of the container, or 384 MiB outside one) is the Go heap soft limit: with 384 MiB the daemon stays near 512 MB of RSS. The OS page cache holds the hot parts of the segments; it is not the daemon's memory, and the kernel takes it back under pressure.

A data dir of a version before 1.1 has segments without key files: the first start writes them once (it reads every row id, so it needs memory for one map of the ids).

## Rebuild and recovery

At start the daemon takes the lock, reads the checkpoint, replays the [WAL](wal.md#recovery) after it, continues each source file from its cursor, and removes temporary files and segments the checkpoint does not list. Segments, indexes and checkpoints can be deleted: ndb builds them again from the NDJSON.

Derived files are written as `tmp`, fsync, `rename`, fsync of the directory. All file access goes through an `fs` interface so tests can inject faults.

## Limits

- `max_line_size` per collection: default 1 MiB, maximum 16 MiB. Engine mode: `line_too_large`. Direct mode: the line goes to quarantine (only its first 4 KiB is copied).
- Large binary values: use the blob store. The document keeps `{"$blob":"sha256:...","size":N,"type":"..."}`.
- Nested objects become columns up to depth 4. A value of another type than the column keeps the exact document in `_raw`; `find` always returns the exact stored document.
