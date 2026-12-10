package collection

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/thadeu/ndb/internal/agg"
	"github.com/thadeu/ndb/internal/prio"
	"github.com/thadeu/ndb/internal/query"
)

// Reads over a collection pattern (logs-2026-*). Each collection runs its
// own plan with its own indexes; the rows are merged here.
//
// Order: the sort keys, then the collection name, then _id (both in the
// direction of the last sort key). With no sort: collection name, then
// insertion order. The order is total, so one position (last row and its
// collection) is a full cursor: each collection derives its own start from
// it (startIn).

// collField is the name of the collection of a row read through a pattern.
// It replaces a field of the same name in the document.
const collField = "_coll"

// Named is one collection of a pattern read.
type Named struct {
	Name string
	C    *Collection
}

// patternRow is a row and the collection it came from.
type patternRow struct {
	row
	coll string
}

// FindMany runs a find over cols, sorted by name. pattern binds the cursor.
func FindMany(ctx context.Context, pattern string, cols []Named, body []byte) (Page, error) {
	qs, err := parseEach(cols, body)
	if err != nil {
		return Page{}, err
	}

	q := qs[0]

	if q.Snapshot {
		return Page{}, query.NewError("invalid_query", "snapshot is not supported on a collection pattern")
	}

	ctx = withCountCap(ctx, q)

	var (
		after   query.Pos
		afterIn string
	)

	if q.After != "" {
		if after, afterIn, err = q.DecodePatternCursor(q.After, pattern); err != nil {
			return Page{}, err
		}
	}

	var (
		rows  []patternRow
		total int
		ex    Explain
	)

	releases := make([]func(), len(cols))

	defer func() {
		for _, release := range releases {
			if release != nil {
				release()
			}
		}
	}()

	readOne := func(i int) (part, error) {
		cur, hasCur, done := startIn(q, cols[i].Name, after, afterIn)
		if done && !q.Count {
			return part{}, nil
		}

		p, release, err := cols[i].C.queryRows(ctx, qs[i], cur, hasCur)
		releases[i] = release

		if done {
			p.rows = nil
		}

		return p, err
	}

	spans := spansFor(qs, cols)
	read := inTime(qs, cols, spans, &ex)

	var parts []part

	order := timeOrder(q, cols, read, spans, after, afterIn != "")

	switch {
	case order != nil:
		parts, read, err = readInTimeOrder(q, order, spans, readOne, &ex)
	case len(q.Sort) == 0 && (!q.Count || q.CountUpTo > 0) && q.Per == nil && q.Limit > 0:
		parts, read, err = readInNameOrder(q, read, readOne, &ex)
	default:
		parts, err = runPool(ctx, readWorkers(), len(read), func(k int) (part, error) { return readOne(read[k]) })
	}

	if err != nil {
		return Page{}, err
	}

	ex.Collections = len(read)

	for k, p := range parts {
		for _, r := range p.rows {
			rows = append(rows, patternRow{row: r, coll: cols[read[k]].Name})
		}

		total += p.total
		ex.add(p.ex)
	}

	slices.SortFunc(rows, func(a, b patternRow) int { return cmpAcross(q, a, b) })

	if q.Per != nil {
		rows = firstPer(rows, q.Per.Limit)
	}

	if err := materializeAcross(q, rows, &ex); err != nil {
		return Page{}, err
	}

	return pageAcross(q, pattern, rows, total, ex), nil
}

// firstPer keeps, from rows in their order, the first n of each key: each
// collection gave its own first n of every key.
func firstPer(rows []patternRow, n int) []patternRow {
	count := map[string]int{}
	out := rows[:0]

	for _, r := range rows {
		keep := false

		for _, k := range r.keys {
			if count[k] < n {
				keep = true
			}
		}

		if !keep {
			continue
		}

		for _, k := range r.keys {
			count[k]++
		}

		out = append(out, r)
	}

	return out
}

// materializeAcross reads the documents of the rows of the page only: after
// the skip, up to the limit, over every collection.
func materializeAcross(q *query.Query, rows []patternRow, ex *Explain) error {
	lo := min(q.Skip, len(rows))
	hi := len(rows)

	if q.Limit > 0 {
		hi = min(hi, lo+q.Limit)
	}

	for i := lo; i < hi; i++ {
		one := []row{rows[i].row}

		if err := materialize(one, ex); err != nil {
			return err
		}

		rows[i].row = one[0]
	}

	return nil
}

// patternWorkers is the most collections of a pattern (or partitions) one
// read runs at once. Each one also runs its own units (ScanWorkers).
var patternWorkers = 4

// readWorkers is patternWorkers, but no more than the CPUs: on one CPU four
// collections at once take as long as one after the other, and hold four
// group tables.
func readWorkers() int {
	return max(min(patternWorkers, int(prio.CPUs())), 1)
}

// AggregateMany runs a pipeline over cols: one group table per collection,
// merged, then the stages after the group stage.
func AggregateMany(ctx context.Context, cols []Named, body []byte) (Page, error) {
	ps := make([]*agg.Pipeline, len(cols))

	for i, n := range cols {
		p, err := n.C.ParseAggregate(body)
		if err != nil {
			return Page{}, err
		}

		ps[i] = p
	}

	p := ps[0]

	if err := p.CheckCursor(); err != nil {
		return Page{}, err
	}

	qs := make([]*query.Query, len(cols))

	for i := range ps {
		qs[i] = ps[i].Query
	}

	var skipped Explain

	read := inTime(qs, cols, spansFor(qs, cols), &skipped)

	// once runs the group stage over the collections, each one with the
	// pipeline pass gives for its own.
	once := func(pass func(*agg.Pipeline) *agg.Pipeline) (aggPart, error) {
		budget := cols[0].C.budget()

		all, exs, err := foldAgg(ctx, readWorkers(), len(read), func(k int) (aggPart, error) {
			part, _, err := cols[read[k]].C.aggTable(ctx, pass(ps[read[k]]), budget)

			return part, err
		})
		if err != nil {
			return aggPart{}, err
		}

		for _, ex := range exs {
			all.ex.add(ex)
		}

		if all.tbl == nil {
			all.tbl = pass(p).NewTable(budget)
		}

		return all, nil
	}

	all, err := once(func(x *agg.Pipeline) *agg.Pipeline { return x })

	if overGroupLimit(err) && p.Passes() {
		rows, all, err := inPasses(p, func(k, i int) (aggPart, error) {
			return once(func(x *agg.Pipeline) *agg.Pipeline { return x.Pass(k, i) })
		})
		if err != nil {
			return Page{}, err
		}

		all.ex.Collections, all.ex.CollectionsSkipped = len(read), skipped.CollectionsSkipped

		return finishPasses(p, rows, all, "pattern")
	}

	if err != nil {
		return Page{}, err
	}

	all.ex.Collections, all.ex.CollectionsSkipped = len(read), skipped.CollectionsSkipped

	return finishAgg(p, all, "pattern")
}

func parseEach(cols []Named, body []byte) ([]*query.Query, error) {
	qs := make([]*query.Query, len(cols))

	for i, n := range cols {
		q, err := n.C.ParseQuery(body)
		if err != nil {
			return nil, err
		}

		qs[i] = q
	}

	return qs, nil
}

// Reader is the collection that answers the reads: c itself (a Direct
// collection has an inner one).
func (c *Collection) Reader() *Collection {
	return c
}

// queryRows is the top-k rows of q after cur in this collection, with the
// total number of matches. Their documents are not read yet: release lets
// the segments go once the caller materialized the rows it keeps.
func (c *Collection) queryRows(ctx context.Context, q *query.Query, cur query.Pos, hasCur bool) (part, func(), error) {
	src := c.source(q)

	parts, err := c.execute(ctx, q, src, cur, hasCur)
	if err != nil {
		src.release()

		return part{}, func() {}, err
	}

	rows, total, ex := merge(q, parts)

	return part{rows: rows, total: total, ex: ex}, src.release, nil
}

// idLast sorts after every _id; "" sorts before every one.
var idLast = string([]byte{0xff})

// startIn is where the rows of coll start, after the last row (after, in
// collection afterIn) of the previous page. done: coll has no rows left.
func startIn(q *query.Query, coll string, after query.Pos, afterIn string) (query.Pos, bool, bool) {
	if afterIn == "" {
		return query.Pos{}, false, false
	}

	c := q.Flip(strings.Compare(coll, afterIn))

	if len(q.Sort) == 0 {
		return after, c == 0, c < 0
	}

	switch {
	case c == 0:
		return after, true, false
	case c < 0:
		// coll sorts before afterIn: a tie on the keys was already read.
		return query.Pos{Keys: after.Keys, ID: lastID(q)}, true, false
	default:
		// coll sorts after afterIn: a tie on the keys is still to read.
		return query.Pos{Keys: after.Keys, ID: firstID(q)}, true, false
	}
}

// lastID is the _id that sorts after every _id in the result order of q.
func lastID(q *query.Query) string {
	if q.Flip(1) > 0 {
		return idLast
	}

	return ""
}

func firstID(q *query.Query) string {
	if q.Flip(1) > 0 {
		return ""
	}

	return idLast
}

// cmpAcross orders rows of many collections; see the notes above.
func cmpAcross(q *query.Query, a, b patternRow) int {
	if len(q.Sort) == 0 {
		return cmp.Or(strings.Compare(a.coll, b.coll), cmp.Compare(a.Seq, b.Seq))
	}

	return cmp.Or(
		q.CmpKeys(a.Pos, b.Pos),
		q.Flip(strings.Compare(a.coll, b.coll)),
		q.Flip(strings.Compare(a.ID, b.ID)),
	)
}

// pageAcross applies skip and limit to the sorted rows and adds _coll to
// each row.
func pageAcross(q *query.Query, pattern string, rows []patternRow, total int, ex Explain) Page {
	rows = rows[min(q.Skip, len(rows)):]

	more := q.Limit > 0 && len(rows) > q.Limit

	if more {
		rows = rows[:q.Limit]
	}

	page := Page{Rows: make([]json.RawMessage, len(rows)), Plan: "pattern", Examined: ex.RowsRead}
	proj := newProjector(q.Fields)

	for i, r := range rows {
		doc := proj.apply(r.doc)

		if q.Versions {
			doc = withVersion(doc, r.v)
		}

		page.Rows[i] = prependField(withoutField(doc, collField), collField, strconv.AppendQuote(nil, r.coll))
	}

	if q.Count {
		page.setTotal(q, total)
	}

	if more {
		last := rows[len(rows)-1]
		page.Next = q.EncodePatternCursor(last.Pos, pattern, last.coll)
	}

	if q.Explain {
		ex.Plan, ex.RowsMatched = "pattern", total
		page.Explain = &ex
	}

	return page
}

// withoutField removes a top-level key from doc. Only a doc that has the key
// is decoded.
func withoutField(doc json.RawMessage, key string) json.RawMessage {
	if !bytes.Contains(doc, []byte(strconv.Quote(key))) {
		return doc
	}

	var m map[string]json.RawMessage

	if json.Unmarshal(doc, &m) != nil {
		return doc
	}

	if _, ok := m[key]; !ok {
		return doc
	}

	delete(m, key)

	out, err := json.Marshal(m)
	if err != nil {
		return doc
	}

	return out
}

// colSpan is the time span of one collection of a pattern read.
type colSpan struct {
	lo, hi int64
	ok     bool
}

// usesTime tells if q has a condition or a first sort key on the time field
// of n: only then a read needs the span of the collection.
func usesTime(q *query.Query, n Named) bool {
	field := n.C.def.Time

	if q == nil || field == "" {
		return false
	}

	if len(q.Sort) > 0 && q.Sort[0].Path == field {
		return true
	}

	for _, cd := range q.Indexable() {
		if cd.Path == field && allTimes(cd.Vals) {
			return true
		}
	}

	return false
}

// spansFor reads the time span of each collection, or gives nil when the
// queries do not use time.
func spansFor(qs []*query.Query, cols []Named) []colSpan {
	need := false

	for i := range cols {
		need = need || usesTime(qs[i], cols[i])
	}

	if !need {
		return nil
	}

	spans := make([]colSpan, len(cols))

	for i, n := range cols {
		spans[i].lo, spans[i].hi, spans[i].ok = n.C.TimeSpan()
	}

	return spans
}

// inTime is the indexes of the collections to read: the ones whose time
// span a time condition of their query allows. It counts the others in
// ex.CollectionsSkipped.
func inTime(qs []*query.Query, cols []Named, spans []colSpan, ex *Explain) []int {
	read := make([]int, 0, len(cols))

	for i, n := range cols {
		if spans != nil && timeExcluded(qs[i], n, spans[i]) {
			ex.CollectionsSkipped++

			continue
		}

		read = append(read, i)
	}

	return read
}

// timeExcluded tells if no document of n can match the time conditions of
// q: its span is empty, or out of a condition.
func timeExcluded(q *query.Query, n Named, s colSpan) bool {
	if q == nil || !s.ok {
		return false
	}

	z := timeZone{lo: s.lo, hi: s.hi, ok: true}

	for _, cd := range q.Indexable() {
		if cd.Path == n.C.def.Time && allTimes(cd.Vals) && timeExcludes(z, cd) {
			return true
		}
	}

	return false
}

// timeOrder is the collections of read in the order of a sort by their time
// field (ascending: by earliest instant; descending: by latest), without
// the ones the cursor already passed, or nil when the read cannot go in
// that order: a count of every match, a per, no limit, a sort on another
// field, or a collection with no span. A capped count goes in that order
// and stops once it is over its number.
func timeOrder(q *query.Query, cols []Named, read []int, spans []colSpan, after query.Pos, hasAfter bool) []int {
	if spans == nil || len(q.Sort) == 0 || q.Count && q.CountUpTo == 0 || q.Per != nil || q.Limit <= 0 {
		return nil
	}

	desc := q.Sort[0].Desc
	order := make([]int, 0, len(read))

	for _, i := range read {
		s := spans[i]

		if !s.ok || cols[i].C.def.Time != q.Sort[0].Path {
			return nil
		}

		if s.lo > s.hi {
			continue
		}

		if hasAfter && len(after.Keys) > 0 && after.Keys[0].Kind == query.Time {
			t := after.Keys[0].Int

			if !desc && s.hi < t || desc && s.lo > t {
				continue
			}
		}

		order = append(order, i)
	}

	slices.SortStableFunc(order, func(a, b int) int {
		if desc {
			return cmp.Compare(spans[b].hi, spans[a].hi)
		}

		return cmp.Compare(spans[a].lo, spans[b].lo)
	})

	return order
}

// readInTimeOrder reads the collections one at a time in time order and
// stops once the page is full and the next collection holds no instant
// that sorts before its last row: a page of the newest calls reads the
// newest partitions only. A row whose key is not a time turns the stop
// off. It gives the parts and the collections read.
// readInNameOrder reads a page with no sort: its order is the collection
// name, then insertion, so the collections are read one after the other,
// in name order, until the page is full (and a capped count is over its
// number). A scan with no index then stops in the first collections that
// hold matches, not in each one.
func readInNameOrder(q *query.Query, read []int, readOne func(int) (part, error), ex *Explain) ([]part, []int, error) {
	need := q.Skip + q.Limit + 1

	var (
		parts []part
		done  []int
		rows  int
		total int
	)

	for k, i := range read {
		if rows >= need && (!q.Count || q.CountOver(total)) {
			ex.CollectionsSkipped += len(read) - k

			break
		}

		p, err := readOne(i)
		if err != nil {
			return nil, nil, err
		}

		parts, done = append(parts, p), append(done, i)
		rows += len(p.rows)
		total += p.total
	}

	return parts, done, nil
}

func readInTimeOrder(q *query.Query, order []int, spans []colSpan, readOne func(int) (part, error), ex *Explain) ([]part, []int, error) {
	desc := q.Sort[0].Desc
	need := q.Skip + q.Limit + 1

	var (
		parts []part
		read  []int
		times []int64
		total int
	)

	canStop := true

	for k, i := range order {
		if canStop && len(times) >= need && (!q.Count || q.CountOver(total)) {
			slices.Sort(times)

			last := times[need-1]

			if desc {
				last = times[len(times)-need]
			}

			if !desc && last < spans[i].lo || desc && last > spans[i].hi {
				ex.CollectionsSkipped += len(order) - k

				break
			}
		}

		p, err := readOne(i)
		if err != nil {
			return nil, nil, err
		}

		parts, read = append(parts, p), append(read, i)
		total += p.total

		for _, r := range p.rows {
			if len(r.Keys) == 0 || r.Keys[0].Kind != query.Time {
				canStop = false

				continue
			}

			times = append(times, r.Keys[0].Int)
		}
	}

	return parts, read, nil
}
