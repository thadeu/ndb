# P3 — Take the index with the fewest rows for a filter and for a count

Found on a hosted server of 1 vCPU with 2 million notes (2026-12-08). The search

```json
{ "query": { "status": "issued", "municipality_ibge": "3550308", "tenant_id": "ten_020" },
  "sort": { "issued_at": -1 }, "limit": 1000 }
```

takes about 400 ms with an answer envelope (which counts by default) and about 100 ms with
`"count": false`. The page is read in the order of `"tenant_id,issued_at"` since 1.43.2. The
300 ms are the count: it reads the 100 000 notes of the city, because the filter takes the
index of `municipality_ibge`. The index of `tenant_id` gives 30 000 rows.

## The cause

`indexedSource` (`internal/collection/read.go`) takes the first condition that has a ready
index, in the order of the conditions (by field name). It does not look at how many rows each
index gives. The same holds for `byCompound` on a tie (the first by name).

`compoundOrder` (the ordered read) already takes the index with the fewest rows on a tie
(1.43.2): it reads each candidate with `byRanges` and counts. That is cheap for two compound
indexes; it is not for every index of one field: to count the rows of `status = issued`
(1.6 million) costs more than the read it would save.

## What is needed

- An estimate of the rows of a value (or of a range) of an index, with no read of its keys: a
  count per key block in the key file of each segment (`internal/segment/keys.go`), and the
  size of the posting of a value in the index of the memtable.
- `indexedSource` and `byCompound` take the index with the smallest estimate, among the
  conditions that an index can answer.
- The estimate must not cost on a write: measure the seal and the compaction with `make bench`
  before and after.
- `explain` says the estimate of the index it took (`rows_estimated`), so a slow search shows
  a wrong choice.
- Tests: a filter on two indexed fields takes the one with the fewest rows, for a search, a
  count and an aggregate `$match`; the answers are the same as a scan.
- Docs: `docs/dev/query.md` (how the index of a filter is taken).

## Also seen

- A filter on two fields with a compound index and an index of one field (`customer` and
  `city`, with `"city,n"` and `"customer"`) takes the compound index and reads 4000 rows for
  10 matches. The same estimate fixes it.

## Until then

`"count": 10000` stops the count early ("at least 10 000"), and `"count": false` does not
count. The page itself is fast.
