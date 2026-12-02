# Shell examples

Examples for each command of [`ndb shell`](shell.md), with the SQL that does the same. Copy a line, change the names, and run it. To type the SQL itself, use [SQL mode](shell.md#sql-mode) (`\sql`).

The examples use two collections: `orders` (`_id`, `customer_id`, `status`, `total`, `items`, `tags`, `created_at`) and `customers` (`_id`, `name`, `email`, `city`).

## How a command reads

```
find  orders  {"status": "paid"}  sort {"total": -1}  limit 10  skip 20
│     │       │                   │                   │         │
verb  coll    the query (WHERE)   ORDER BY            LIMIT     OFFSET
```

- The **query** is the first JSON value after the collection. It is the `WHERE`: `{}` is all rows.
- After the query come **keywords with a value**: `sort {..}`, `limit n`, `skip n`, in any order.
- A JSON value starts with `{` or `[`. Do not put it in quotes: `'{"a": 1}'` is a name, not JSON.
- The shell does not read the query. The daemon does. A field that does not exist is not an error: it matches no rows.

## Common mistakes

| You typed | What happens | Type this |
|---|---|---|
| `find orders {} {"total": -1}` | `error: client: column 18: {"total": -1} needs a value`: a second JSON value is read as a keyword | `find orders {} sort {"total": -1}` |
| `find orders {"sort": {"total": -1}}` | `0 rows`: this is a filter on a field named `sort` | `find orders sort {"total": -1}` |
| `find orders '{"status": "paid"}'` | `needs a value`: a value in quotes is a name | `find orders {"status": "paid"}` |
| `find orders {} 10` | `needs a value`: a number needs its keyword | `find orders {} limit 10` |
| `find orders {"total": > 100}` | `error: client: ...`: not JSON | `find orders {"total": {"$gt": 100}}` |
| `find orders {"_id": ""}` | `0 rows`: no row has an empty id | `find orders` |

## find: SELECT

`select` is the same command as `find`: `select orders {"status": "paid"} sort {"total": -1} limit 10`. Use the word you like.

The query can be left out. Then `find orders sort {"total": -1}` is the same as `find orders {} sort {"total": -1}`.

```
# SELECT * FROM orders
find orders

# SELECT * FROM orders LIMIT 5
find orders limit 5

# SELECT * FROM orders ORDER BY created_at DESC
find orders sort {"created_at": -1}

# SELECT * FROM orders ORDER BY created_at DESC LIMIT 10
find orders sort {"created_at": -1} limit 10

# SELECT * FROM orders ORDER BY created_at DESC LIMIT 10 OFFSET 20 (page 3)
find orders sort {"created_at": -1} limit 10 skip 20

# ORDER BY status ASC, total DESC
find orders sort {"status": 1, "total": -1}
```

### WHERE: equal and not equal

```
# WHERE status = 'paid'
find orders {"status": "paid"}

# WHERE status = 'paid' AND customer_id = 'c1'
find orders {"status": "paid", "customer_id": "c1"}

# WHERE status <> 'paid'   (also the rows with no status)
find orders {"status": {"$ne": "paid"}}

# WHERE status IN ('paid', 'shipped')
find orders {"status": {"$in": ["paid", "shipped"]}}

# WHERE status NOT IN ('canceled', 'refunded')
find orders {"status": {"$nin": ["canceled", "refunded"]}}
```

### WHERE: numbers and ranges

```
# WHERE total > 100
find orders {"total": {"$gt": 100}}

# WHERE total >= 100
find orders {"total": {"$gte": 100}}

# WHERE total < 10
find orders {"total": {"$lt": 10}}

# WHERE total BETWEEN 10 AND 100
find orders {"total": {"$gte": 10, "$lte": 100}}

# WHERE status = 'paid' AND total > 100 ORDER BY total DESC LIMIT 5
find orders {"status": "paid", "total": {"$gt": 100}} sort {"total": -1} limit 5
```

### WHERE: dates

A time is an RFC 3339 string. On the `time` field of the collection you can also use [date math](../query.md#date-math) (`now-1d`).

```
# WHERE created_at >= '2026-12-01'
find orders {"created_at": {"$gte": "2026-12-01T00:00:00Z"}}

# WHERE created_at in December 2026
find orders {"created_at": {"$gte": "2026-12-01T00:00:00Z", "$lt": "2027-01-01T00:00:00Z"}}

# the last 24 hours (created_at is the time field of the collection)
find orders {"created_at": {"$gte": "now-1d"}}

# since the start of today, in UTC
find orders {"created_at": {"$gte": "now/d"}}

# this month
find orders {"created_at": {"$gte": "now/M"}}
```

### WHERE: OR, NOT, NULL

```
# WHERE status = 'paid' OR total > 1000
find orders {"$or": [{"status": "paid"}, {"total": {"$gt": 1000}}]}

# WHERE (status = 'paid' OR status = 'shipped') AND total > 100
find orders {"status": {"$in": ["paid", "shipped"]}, "total": {"$gt": 100}}

# WHERE NOT (status = 'paid' OR status = 'shipped')
find orders {"$nor": [{"status": "paid"}, {"status": "shipped"}]}

# WHERE coupon IS NOT NULL   (the field exists)
find orders {"coupon": {"$exists": true}}

# WHERE coupon IS NULL   (no field)
find orders {"coupon": {"$exists": false}}

# WHERE NOT total > 100   (also the rows with no total)
find orders {"total": {"$not": {"$gt": 100}}}
```

### WHERE: LIKE

`$regex` is a regular expression (RE2). `^` is the start, `$` the end. `"$options": "i"` ignores case (`ILIKE`).

```
# WHERE name LIKE 'Ana%'   (uses an index on name)
find customers {"name": {"$regex": "^Ana"}}

# WHERE name LIKE '%Silva%'
find customers {"name": {"$regex": "Silva"}}

# WHERE email LIKE '%@gmail.com'
find customers {"email": {"$regex": "@gmail\\.com$"}}

# WHERE name ILIKE '%ana%'
find customers {"name": {"$regex": "ana", "$options": "i"}}

# WHERE name NOT LIKE 'Test%'
find customers {"name": {"$not": {"$regex": "^Test"}}}
```

### Nested fields and arrays

A dot reaches a field of an object: `"address.city"`. A plain value on an array matches when one element is equal.

```
# the customers in São Paulo   (address is an object)
find customers {"address.city": "São Paulo"}

# the orders with the tag 'vip'   (tags is an array of strings)
find orders {"tags": "vip"}

# the orders with the tag 'vip' or 'eu'
find orders {"tags": {"$in": ["vip", "eu"]}}

# the orders with one item of sku 'a' and quantity 2 or more   (items is an array of objects)
find orders {"items": {"$elemMatch": {"sku": "a", "qty": {"$gte": 2}}}}

# the orders with an item of sku 'a'
find orders {"items.sku": "a"}
```

## get: one row by id

```
# SELECT * FROM orders WHERE _id = 'o1'
get orders o1

# an id with a dash or a colon: no quotes needed
get orders 01a2378f-adc8-77f2-930b-401f7cb685d1
```

`get` reads by the primary key. It is the fastest read. `find orders {"_id": "o1"}` gives the same row, as a list.

## count: SELECT COUNT(*)

```
# SELECT COUNT(*) FROM orders
count orders

# SELECT COUNT(*) FROM orders WHERE status = 'paid'
count orders {"status": "paid"}

# SELECT COUNT(*) FROM orders WHERE created_at >= now() - interval '7 days'
count orders {"created_at": {"$gte": "now-7d"}}
```

## aggregate: GROUP BY

The value is a list of stages: `[ {stage}, {stage}, ... ]`. A field of the document is `"$name"`, with a `$`. See [Aggregate](../aggregate.md) for every stage.

```
# SELECT status, COUNT(*) AS n FROM orders GROUP BY status
aggregate orders [{"$group": {"_id": "$status", "n": {"$count": {}}}}]

# SELECT status, SUM(total), AVG(total) FROM orders GROUP BY status
aggregate orders [{"$group": {"_id": "$status", "sum": {"$sum": "$total"}, "avg": {"$avg": "$total"}}}]

# SELECT MIN(total), MAX(total) FROM orders   (one group: _id null)
aggregate orders [{"$group": {"_id": null, "min": {"$min": "$total"}, "max": {"$max": "$total"}}}]

# ... WHERE status = 'paid' GROUP BY customer_id ORDER BY sum DESC LIMIT 10
aggregate orders [{"$match": {"status": "paid"}}, {"$group": {"_id": "$customer_id", "sum": {"$sum": "$total"}}}, {"$sort": {"sum": -1}}, {"$limit": 10}]

# ... GROUP BY customer_id HAVING COUNT(*) > 5
aggregate orders [{"$group": {"_id": "$customer_id", "n": {"$count": {}}}}, {"$having": {"n": {"$gt": 5}}}]

# SELECT COUNT(DISTINCT customer_id) FROM orders
aggregate orders [{"$group": {"_id": null, "customers": {"$distinct": "$customer_id"}}}]

# SELECT DISTINCT status FROM orders
aggregate orders [{"$group": {"_id": "$status"}}]

# GROUP BY status, customer_id
aggregate orders [{"$group": {"_id": {"status": "$status", "customer": "$customer_id"}, "n": {"$count": {}}}}]

# orders per day: GROUP BY date_trunc('day', created_at)
aggregate orders [{"$group": {"_id": {"$dateTrunc": {"date": "$created_at", "unit": "day"}}, "n": {"$count": {}}}}]

# orders per hour in São Paulo time, the last 24 hours
aggregate orders [{"$match": {"created_at": {"$gte": "now-1d"}}}, {"$group": {"_id": {"$dateTrunc": {"date": "$created_at", "unit": "hour", "timezone": "America/Sao_Paulo"}}, "n": {"$count": {}}}}]

# the quantity sold per sku   (items is an array: one row per item)
aggregate orders [{"$unwind": "$items"}, {"$group": {"_id": "$items.sku", "qty": {"$sum": "$items.qty"}}}, {"$sort": {"qty": -1}}]

# the top 10 customers, with the customer   (a JOIN at the end)
aggregate orders [{"$group": {"_id": "$customer_id", "sum": {"$sum": "$total"}}}, {"$sort": {"sum": -1}}, {"$limit": 10}, {"$lookup": {"from": "customers", "localField": "_id", "foreignField": "_id", "as": "customer"}}]
```

A long pipeline can go on more lines. The shell waits for the closing `]`:

```
default> aggregate orders [
...>   {"$match": {"status": "paid"}},
...>   {"$group": {"_id": "$customer_id", "sum": {"$sum": "$total"}}},
...>   {"$sort": {"sum": -1}}
...> ]
```

## insert: INSERT

```
# INSERT INTO customers (name, email) VALUES ('Ana', 'ana@example.com')   (ndb makes the _id)
insert customers {"name": "Ana", "email": "ana@example.com"}

# with your own id
insert customers {"_id": "c1", "name": "Ana", "email": "ana@example.com"}

# with an object and an array
insert orders {"_id": "o1", "customer_id": "c1", "status": "open", "total": 120.5, "tags": ["vip"], "items": [{"sku": "a", "qty": 2}]}

# INSERT of more rows at one time: a list
insert customers [{"_id": "c2", "name": "Bia"}, {"_id": "c3", "name": "Caio"}]
```

The first `insert` into a new collection makes the collection (unless `allow_implicit: false`).

## update: UPDATE

`update <coll> <query> <update>`. Without `many`, it changes **one** row: the first that matches. The update uses operators (`$set`, `$inc`, ...). See [Write operators](../query.md#write-operators).

```
# UPDATE orders SET status = 'paid' WHERE _id = 'o1'
update orders {"_id": "o1"} {"$set": {"status": "paid"}}

# UPDATE orders SET status = 'paid', paid_at = '...' WHERE _id = 'o1'
update orders {"_id": "o1"} {"$set": {"status": "paid", "paid_at": "2026-12-02T15:00:00Z"}}

# UPDATE orders SET status = 'retry' WHERE status = 'failed'   (all of them: many, asks to confirm)
update orders {"status": "failed"} {"$set": {"status": "retry"}} many

# UPDATE products SET stock = stock - 1 WHERE _id = 'p1' AND stock > 0
update products {"_id": "p1", "stock": {"$gt": 0}} {"$inc": {"stock": -1}}

# UPDATE orders SET coupon = NULL   (remove the field)
update orders {"_id": "o1"} {"$unset": {"coupon": true}}

# add a tag to the array, then remove it
update orders {"_id": "o1"} {"$push": {"tags": "eu"}}
update orders {"_id": "o1"} {"$pull": {"tags": "eu"}}

# INSERT ... ON CONFLICT (_id) DO UPDATE   (upsert)
update products {"_id": "p9"} {"$inc": {"stock": 1}} upsert
```

`update ... many` needs an index on the fields of the query (or the id). Without one, the daemon answers `unindexed_many`. An upsert needs the collection to exist.

## delete: DELETE

Without `many`, it deletes **one** row: the first that matches.

```
# DELETE FROM orders WHERE _id = 'o1'
delete orders {"_id": "o1"}

# DELETE FROM orders WHERE status = 'canceled'   (all of them: many, asks to confirm)
delete orders {"status": "canceled"} many
```

`delete ... many` also needs an index on the fields of the query (or the id), else `unindexed_many`.

## truncate and drop

```
# TRUNCATE orders   (removes the rows, keeps the collection and its indexes)
truncate orders

# DROP TABLE orders
drop orders

# drop more collections, with a pattern
drop 'logs-2025-*'
```

All of them ask you to type the name (or the count) to confirm. `-yes` skips the question.

## watch: see the changes

```
# every change to orders, from now (Ctrl-C stops it)
watch orders

# only the paid ones
watch orders {"status": "paid"}
```

## Look around: \l, \c, \dt, \d, stats

```
# the databases (\l in psql)
\l

# use another database (\c in psql)
\c billing

# the collections (\dt in psql)
\dt

# the collections whose name starts with logs
\dt logs*

# one collection: its settings and indexes (\d in psql)
\d orders

# rows and size of all collections, or of one
stats
stats orders
```

## Output

```
# pretty JSON, one row after the other (like \x in psql); again: back to the table
\x
find orders limit 1

# raw NDJSON, good to copy
\json
```

A wide row is easier to read with `\x`.

## Script mode

```
# one command, NDJSON out
ndb shell -c 'count orders {"status": "paid"}'

# more commands
ndb shell -c 'find orders limit 1' -c 'count orders'

# into jq
ndb shell -c 'find orders {"status": "paid"}' | jq -r '.total'

# a file of commands (a # line is a comment)
ndb shell -yes -f cleanup.ndbsh
```

## What is not there

- **No column list** (`SELECT name, email`): `find` returns the whole row. The `fields` of [Search](../query.md#search) is on the HTTP API, not in the shell yet.
- **No JOIN in `find`**: use `$lookup` at the end of an `aggregate`, or the `lookup` of a search on the HTTP API.
- **No SQL**: the query is JSON, with the operators of MongoDB.
