package collection

import (
	"bytes"
	"context"
	"math/bits"
	"slices"
	"strings"

	"github.com/thadeu/ndb/internal/index"
	"github.com/thadeu/ndb/internal/jsondoc"
	"github.com/thadeu/ndb/internal/prio"
	"github.com/thadeu/ndb/internal/query"
	"github.com/thadeu/ndb/internal/segment"
)

// Ordered reads (Top-N). A page with a limit whose first sort field has a
// key file reads each segment in the order of that file, and stops once it
// holds the rows of the page: a page of 50 rows reads about 50 documents per
// segment, not every match. The key file is the ids (sort by _id), the
// index of the sort field, or a compound index whose first fields the query
// binds with equalities and whose next field is the sort field. A cursor
// starts the read at its key, so each page costs the same.
//
// A row is read in key order, tested with the query, and kept in the top-k
// of its segment. Once the segment holds skip + limit + 1 rows after the
// cursor, a later key sorts after all of them (ties of the last key are
// still read), so the read stops. The top-k of every segment and of the
// memtable merge as in a scan.
//
// Rows that the key file does not order are read first, whole: the rows
// with no key in an index of one field (the field is missing), and the
// overflow rows of a compound index. A filter that the key order does not
// help (most rows fail it) would read many documents one by one: past
// orderBudget rows read, the segment runs the column scan instead.

// maxOrderedRows is the largest page (skip + limit) read in key order.
const maxOrderedRows = 5000

type orderPlan struct {
	// field is the index whose key file gives the order; "" is the ids.
	field string
	desc  bool

	// prefix holds the bound fields of a compound index; the cursor key
	// goes after it.
	prefix []byte

	// span is the part of the key file to read, before the cursor; wide
	// is span without the bound of a condition on the sort field.
	span, wide index.Range

	// missing: read the rows with no key first (an index of one field).
	// overflow: read the overflow rows first (a compound index).
	missing, overflow bool

	// whole: a key of the file ends with the sort value, so two keys
	// compare as their sort values do (the ids, an index of one field, a
	// compound index whose last field is the sort field). orderBound needs
	// it.
	whole bool
}

// name is the key file in the explain.
func (o *orderPlan) name() string {
	if o.field == "" {
		return idField
	}

	return o.field
}

// orderFor is the ordered read of q, or nil when q is not a page whose first
// sort field has a key file. The caller holds c.mu.
func (c *Collection) orderFor(q *query.Query) *orderPlan {
	if c.seal == nil || len(q.Sort) == 0 || q.Limit <= 0 || q.Skip+q.Limit > maxOrderedRows {
		return nil
	}

	if q.Snapshot || q.Count || q.Per != nil || q.Versions {
		return nil
	}

	s := q.Sort[0]

	if s.Path == idField {
		return &orderPlan{desc: s.Desc, whole: true}
	}

	conds := q.Indexable()

	if o := c.compoundOrder(conds, s); o != nil {
		return o
	}

	if sec := c.rd.idx[s.Path]; sec != nil && sec.ready {
		return &orderPlan{field: s.Path, desc: s.Desc, span: oneSide(conds, s), missing: true, whole: true}
	}

	return nil
}

// compoundOrder is the ordered read of the compound index that binds the
// most fields before the sort field, with one value each. When two indexes
// bind as many fields ("city,n" and "tenant,n" for city = x, tenant = y,
// sort n), it is the one whose bound values have the fewest rows: the other
// conditions keep more of its rows, so the page reads fewer documents.
func (c *Collection) compoundOrder(conds []query.Cond, s query.SortKey) *orderPlan {
	type choice struct {
		plan *orderPlan
		sec  *secondary
	}

	var (
		best   []choice
		points int
	)

	for name, sec := range c.rd.idx {
		if !sec.ready || !index.Compound(name) {
			continue
		}

		fields := index.Fields(name)
		b := bind(sec, conds)

		if b.points == 0 || b.points >= len(fields) || fields[b.points] != s.Path || len(b.prefixes) != 1 || b.points < points {
			continue
		}

		if b.points > points {
			best, points = nil, b.points
		}

		prefix := b.prefixes[0]
		span := index.PrefixRange(prefix)

		if cd := b.lower; !s.Desc && cd != nil {
			span = index.Intersect(span, index.TupleCmp(prefix, cd.Op, cd.Vals[0]))
		}

		if cd := b.upper; s.Desc && cd != nil {
			span = index.Intersect(span, index.TupleCmp(prefix, cd.Op, cd.Vals[0]))
		}

		plan := &orderPlan{field: name, desc: s.Desc, prefix: prefix, span: span, wide: index.PrefixRange(prefix), overflow: true, whole: len(fields) == b.points+1}

		best = append(best, choice{plan, sec})
	}

	if len(best) == 0 {
		return nil
	}

	slices.SortFunc(best, func(a, b choice) int { return strings.Compare(a.plan.field, b.plan.field) })

	if len(best) == 1 {
		return best[0].plan
	}

	pick, fewest := best[0], -1

	for _, each := range best {
		rows := c.byRanges(each.sec, []index.Range{each.plan.wide}, false).rows()

		if fewest < 0 || rows < fewest {
			pick, fewest = each, rows
		}
	}

	return pick.plan
}

// oneSide is the part of an index of one field that a read in the sort
// direction needs: from the bound where it starts (the lower one going up,
// the upper one going down). The other bound needs no narrowing: the read
// stops at the end of the page.
func oneSide(conds []query.Cond, s query.SortKey) index.Range {
	lower, upper := rangeOn(conds, s.Path)

	if cd := lower; !s.Desc && cd != nil {
		return index.Cmp(cd.Op, cd.Vals[0])
	}

	if cd := upper; s.Desc && cd != nil {
		return index.Cmp(cd.Op, cd.Vals[0])
	}

	return index.Range{}
}

// orderKeys is the key file of o in segment r, or nil when the segment has
// none yet (an index still building). The caller holds c.mu.
func orderKeys(r segment.Reader, o *orderPlan) *segment.Keys {
	ref, ok := r.(*segRef)
	if !ok {
		return nil
	}

	if o.field == "" {
		return ref.ids
	}

	return ref.keys[o.field]
}

// seekKey is the key of the cursor position in the key file of o.
func (o *orderPlan) seekKey(cur query.Pos) []byte {
	// In _id order the key is the _id. Seek by the key, not by cur.ID: a
	// pattern read gives a partition a cursor whose ID is only a tie-break
	// (before or after every _id), the key being the last row of another
	// partition.
	if o.field == "" {
		if len(cur.Keys) > 0 && cur.Keys[0].Kind == query.String {
			return []byte(cur.Keys[0].Str)
		}

		return []byte(cur.ID)
	}

	return append(append([]byte(nil), o.prefix...), index.Encode(cur.Keys[0])...)
}

// from is the span of o that a read after cur covers. A document with an
// array has one key per element, and it sorts by its smallest element (the
// largest going down), which may be out of the bound of a condition that
// another element matches: with arrays, the read is wide.
func (o *orderPlan) from(cur query.Pos, hasCur, arrays bool) index.Range {
	span := o.span

	if arrays {
		span = o.wide
	}

	if !hasCur {
		return span
	}

	seek := o.seekKey(cur)

	if !o.desc && (span.Lo == nil || bytes.Compare(seek, span.Lo) > 0) {
		span.Lo, span.LoIncl = seek, true
	}

	if o.desc && (span.Hi == nil || bytes.Compare(seek, span.Hi) < 0) {
		span.Hi, span.HiIncl = seek, true
	}

	return span
}

// orderBudget is how many documents a segment may read in key order before
// it gives up for the column scan.
func orderBudget(need int) int {
	return max(256, 8*need)
}

// orderedSegment reads one segment in the order of its key file. See the
// notes above.
func (c *Collection) orderedSegment(ctx context.Context, q *query.Query, s segSnap, o *orderPlan, cur query.Pos, hasCur bool, bound []byte) (part, error) {
	ref, ok := s.r.(*segRef)

	if !ok || s.order == nil {
		return c.scanSegment(ctx, q, s, cur, hasCur)
	}

	vq := visibleQuery(q, s, c.hideBounds(c.clock()))
	rd := &orderedRead{q: vq, ref: ref, live: s.live, seen: newBitset(ref.Len()), cur: cur, hasCur: hasCur, top: newTopK(vq)}
	rd.keys = readKeys(vq, []string{idField})

	need := q.Skip + q.Limit + 1
	budget := orderBudget(need)

	if many, err := rd.tooManyExtra(s.order, o, budget); err != nil || many {
		if err != nil {
			return part{}, err
		}

		return c.scanSegment(ctx, q, s, cur, hasCur)
	}

	if err := rd.extra(s.order, o); err != nil {
		return part{}, err
	}

	var (
		accepted int
		last     []byte
		failed   error
		over     bool
	)

	visit := func(e segment.KeyEntry) bool {
		if accepted >= need && !bytes.Equal(e.Key, last) {
			return false
		}

		if rd.p.ex.RawFetched >= budget {
			over = true

			return false
		}

		if rd.p.ex.RowsRead&255 == 0 {
			if err := prio.Step(ctx, 256); err != nil {
				failed = err

				return false
			}
		}

		kept, err := rd.row(e.Row)
		if err != nil {
			failed = err

			return false
		}

		if kept {
			accepted++
			last = e.Key
		}

		return true
	}

	arrays := o.field != "" && c.multiRows(ref, o.field, s.order).count() > 0
	span := o.from(cur, hasCur, arrays)

	// The page ends at bound over all the segments (orderBound): no key
	// past it is in the page.
	if bound != nil && !o.desc && (span.Hi == nil || bytes.Compare(bound, span.Hi) < 0) {
		span.Hi, span.HiIncl = bound, true
	}

	if bound != nil && o.desc && (span.Lo == nil || bytes.Compare(bound, span.Lo) > 0) {
		span.Lo, span.LoIncl = bound, true
	}

	var err error

	if o.desc {
		err = s.order.RangeDesc(span.Lo, span.Hi, span.LoIncl, span.HiIncl, visit)
	} else {
		err = s.order.Range(span.Lo, span.Hi, span.LoIncl, span.HiIncl, visit)
	}

	switch {
	case err != nil:
		return part{}, err
	case failed != nil:
		return part{}, failed
	case over:
		return c.scanSegment(ctx, q, s, cur, hasCur)
	}

	if rd.p.ex.RowsRead > 0 {
		rd.p.ex.RowGroupsRead = 1
	}

	rd.p.rows = rd.top.sorted()

	return rd.p, nil
}

// orderBound is the key of the last row of the page of q over all the
// segments, from the key files alone: the key that need live rows come
// before (skip + limit + 1 at first, more when a read was short: see
// execute). Each segment gives its first need
// keys in the sort direction; the need-th of them all, in order, is the
// bound. No row past it is in the page when every row before it matches,
// and execute checks that. nil is no bound: no ordered read, a key file
// whose keys do not end with the sort value, an index of one field (its
// rows with no key are read apart), a segment with no key file yet, with
// overflow rows or with a document of many keys (an array), or fewer than
// need keys.
func (c *Collection) orderBound(q *query.Query, segs []segSnap, o *orderPlan, cur query.Pos, hasCur bool, need int) []byte {
	// The rows that the key order leaves out (no key, overflow) are read
	// whole and may fill the page with rows that sort after the bound: with
	// them there is no bound.
	if o == nil || !o.whole || o.missing || len(segs) < 2 {
		return nil
	}

	span := o.from(cur, hasCur, false)

	var all [][]byte

	for _, s := range segs {
		ref, ok := s.r.(*segRef)

		if !ok || s.order == nil {
			return nil
		}

		if o.field != "" && c.multiRows(ref, o.field, s.order).count() > 0 {
			return nil
		}

		if o.overflow && hasOverflow(s.order) {
			return nil
		}

		n := 0

		visit := func(e segment.KeyEntry) bool {
			if !s.live.has(e.Row) {
				return true
			}

			all = append(all, e.Key)
			n++

			return n < need
		}

		var err error

		if o.desc {
			err = s.order.RangeDesc(span.Lo, span.Hi, span.LoIncl, span.HiIncl, visit)
		} else {
			err = s.order.Range(span.Lo, span.Hi, span.LoIncl, span.HiIncl, visit)
		}

		if err != nil {
			return nil
		}
	}

	if len(all) < need {
		return nil
	}

	slices.SortFunc(all, bytes.Compare)

	if o.desc {
		return all[len(all)-need]
	}

	return all[need-1]
}

// widerBound is how many rows the bound of the next read covers, after a
// read up to the key of row want kept only kept rows of the need of the
// page: the share that passed, a quarter more, and at least twice as many.
func widerBound(want, need, kept int) int {
	return max(2*want, want*need/max(kept, 1)*5/4+16)
}

// hasOverflow tells whether the key file of a compound index has overflow
// rows. A read error says yes: the caller then sets no bound.
func hasOverflow(keys *segment.Keys) bool {
	found := false
	ov := index.Overflow()

	err := keys.Range(ov.Lo, ov.Hi, ov.LoIncl, ov.HiIncl, func(segment.KeyEntry) bool {
		found = true

		return false
	})

	return found || err != nil
}

// orderedRead is the state of one segment read in key order.
type orderedRead struct {
	q      *query.Query
	ref    *segRef
	live   bitset
	seen   bitset
	keys   []string
	cur    query.Pos
	hasCur bool
	top    *topK
	p      part
}

// tooManyExtra tells if the rows with no key (a sparse index) are more
// than the budget: read one by one, they would cost more than a scan.
func (rd *orderedRead) tooManyExtra(keys *segment.Keys, o *orderPlan, budget int) (bool, error) {
	if !o.missing {
		return false, nil
	}

	rows, err := rd.ref.noKeyRows(o.field, keys)
	if err != nil {
		return false, err
	}

	n := 0

	for i, word := range rows {
		if i < len(rd.live) {
			n += bits.OnesCount64(word & rd.live[i])
		}
	}

	return n > budget, nil
}

// extra reads the rows that the key order leaves out (see the notes).
func (rd *orderedRead) extra(keys *segment.Keys, o *orderPlan) error {
	if o.missing {
		rows, err := rd.ref.noKeyRows(o.field, keys)
		if err != nil {
			return err
		}

		for at := range rows.each() {
			if _, err := rd.row(at); err != nil {
				return err
			}
		}
	}

	if !o.overflow {
		return nil
	}

	var failed error

	ov := index.Overflow()

	err := keys.Range(ov.Lo, ov.Hi, ov.LoIncl, ov.HiIncl, func(e segment.KeyEntry) bool {
		_, failed = rd.row(e.Row)

		return failed == nil
	})
	if err != nil {
		return err
	}

	return failed
}

// row tests one row of the segment and keeps it in the top-k. kept is true
// when the row matches and comes after the cursor. A row that is not live,
// or was read already (another key of an array), is passed.
func (rd *orderedRead) row(at int) (bool, error) {
	if !rd.live.has(at) || rd.seen.has(at) {
		return false, nil
	}

	rd.seen.set(at)
	rd.p.ex.RowsRead++

	doc, err := rd.ref.Raw(at)
	if err != nil {
		return false, err
	}

	rd.p.ex.RawFetched++

	var m map[string]any

	if rd.keys != nil {
		m, err = jsondoc.Pick(doc, rd.keys)
	} else {
		m, err = query.Decode(doc)
	}

	if err != nil || m == nil || !rd.q.Match(m) {
		return false, nil
	}

	rd.p.total++

	id, _ := m[idField].(string)
	pos := query.Pos{Keys: rd.q.SortKeys(m), ID: id}

	if rd.hasCur && rd.q.Cmp(pos, rd.cur) <= 0 {
		return false, nil
	}

	rd.top.add(row{Pos: pos, doc: doc})

	return true, nil
}

// noKeyRows are the rows of r with no key in the index file of field (the
// field is missing): read once per segment and field, and kept.
func (r *segRef) noKeyRows(field string, keys *segment.Keys) (bitset, error) {
	r.multiMu.Lock()
	defer r.multiMu.Unlock()

	if rows, ok := r.nokey[field]; ok {
		return rows, nil
	}

	rows := newBitset(r.Len())

	for i := range r.Len() {
		rows.set(i)
	}

	err := keys.Range(nil, nil, true, true, func(e segment.KeyEntry) bool {
		rows.clear(e.Row)

		return true
	})
	if err != nil {
		return nil, err
	}

	if r.nokey == nil {
		r.nokey = map[string]bitset{}
	}

	r.nokey[field] = rows

	return rows, nil
}
