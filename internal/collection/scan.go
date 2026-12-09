package collection

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thadeu/ndb/internal/jsondoc"
	"github.com/thadeu/ndb/internal/prio"
	"github.com/thadeu/ndb/internal/query"
	"github.com/thadeu/ndb/internal/segment"
)

// Scans (plan §11.2, §11.4). A scan reads the memtable entries, and the live
// rows of each segment. Each unit (the memtable, one segment) runs on a
// bounded pool, and its top-k rows are merged at the end.
//
// Liveness is a snapshot: at the start, every sealed entry marks its row in
// a bitset per segment. A row that a later write replaced is then still
// visible to this query, as the snapshot rules (read.go) say.

// source is what one query reads, taken under c.mu.RLock. For an id or
// index plan it holds the candidate entries. For a scan it holds the
// memtable entries and the live bits of every segment.
type source struct {
	plan  string
	cands []cand
	segs  []segSnap

	// held are the segments this query keeps open; release drops them.
	held []*segRef

	// order is the ordered read of a sorted page (ordered.go), or nil.
	order *orderPlan
}

// atMost tells if the source gives n rows or fewer: the candidates of the
// memtable and the live rows of its segments. A sorted page of so few rows
// reads them and sorts them; a read in the order of the sort index would
// walk its whole key file to find them.
// rows is how many rows the source gives: the candidates of the memtable
// and the live rows of its segments.
func (s source) rows() int {
	n := len(s.cands)

	for i := range s.segs {
		n += s.segs[i].live.count()
	}

	return n
}

func (s source) atMost(n int) bool {
	rows := len(s.cands)

	for i := range s.segs {
		if rows > n {
			return false
		}

		rows += s.segs[i].live.count()
	}

	return rows <= n
}

func (s source) release() {
	releaseAll(s.held)
}

type segSnap struct {
	r      segment.Reader
	groups []segment.Group
	live   bitset

	// first is the index of groups[0] in the segment: a big segment is cut
	// into units of row groups (splitSegs), so a read uses every core.
	first int

	// exact: live holds the matches themselves (the hits of an index for
	// the only condition), so a count needs no read of the group.
	exact bool

	// order is the key file of the ordered read in this segment, or nil.
	order *segment.Keys
}

// part is the result of one unit: its top-k rows, the matches, and the counters.
type part struct {
	rows  []row
	total int
	ex    Explain
}

// scanSource takes the memtable entries and a copy of the live bits of each
// segment. It runs under c.mu.RLock.
func (c *Collection) scanSource() source {
	src := source{plan: "scan", cands: make([]cand, 0, len(c.durable.docs))}

	for id, e := range c.durable.docs {
		src.cands = append(src.cands, cand{id, e})
	}

	if c.seal == nil {
		return src
	}

	for _, r := range c.seal.readers {
		src.segs = append(src.segs, segSnap{r: r, groups: r.Groups(), live: r.live.clone()})
	}

	return src
}

func setLive(bits []uint64, row int) {
	bits[row>>6] |= 1 << (uint(row) & 63)
}

func isLive(bits []uint64, row int) bool {
	return bits[row>>6]&(1<<(uint(row)&63)) != 0
}

func liveIn(bits []uint64, g segment.Group) int {
	n := 0

	for row := g.Start; row < g.Start+g.Rows; row++ {
		if isLive(bits, row) {
			n++
		}
	}

	return n
}

// execute runs unit 0 (the candidates) and one unit per segment (or part
// of a big segment) on the pool.
func (c *Collection) execute(ctx context.Context, q *query.Query, src source, cur query.Pos, hasCur bool) ([]part, error) {
	segs := src.segs

	// A count counts most row groups from their bits once its top-k holds
	// the first rows; parts of one segment would each read a group for
	// their own top-k first, so a count keeps one unit per segment.
	// An ordered read walks the key file of a whole segment. A page with no
	// sort finds its rows in the first groups of a segment and stops there.
	pageOnly := len(q.Sort) == 0 && q.Per == nil

	if !q.Count && src.order == nil && !pageOnly {
		segs = splitSegs(segs, c.scanWorkers)
	}

	run := func(bound []byte) ([]part, error) {
		return runPool(ctx, c.scanWorkers, 1+len(segs), func(i int) (part, error) {
			if i == 0 {
				return c.evalCands(ctx, q, src, cur, hasCur)
			}

			if src.order != nil {
				return c.orderedSegment(ctx, q, segs[i-1], src.order, cur, hasCur, bound)
			}

			return c.scanSegment(ctx, q, segs[i-1], cur, hasCur)
		})
	}

	// An ordered read first asks the key files for the key of the last row
	// of the page over every segment, and reads each segment up to it. When
	// the segments then hold fewer rows than the page (a condition that the
	// index does not bind fails some), it reads again up to the key of a
	// later row, as many rows further as the share that failed tells; past
	// the budget of an ordered read, it reads with no bound.
	need := q.Skip + q.Limit + 1
	want := need
	bound := c.orderBound(q, segs, src.order, cur, hasCur, want)

	parts, err := run(bound)
	if err != nil {
		return nil, err
	}

	for bound != nil {
		kept := 0

		for _, p := range parts[1:] {
			kept += len(p.rows)
		}

		if kept >= need {
			break
		}

		if want = widerBound(want, need, kept); want > orderBudget(need) {
			bound = nil
		} else {
			bound = c.orderBound(q, segs, src.order, cur, hasCur, want)
		}

		if parts, err = run(bound); err != nil {
			return nil, err
		}
	}

	countSegments(segs, func(i int) int { return parts[i+1].ex.RowGroupsRead }, &parts[0].ex)

	return parts, nil
}

// splitSegs cuts the segments into about n units of row groups when there
// are fewer segments than n: one big segment (a large direct collection, a
// partition just compacted) is read by every worker, not by one. Each unit
// keeps its own top-k or group table, merged at the end.
func splitSegs(segs []segSnap, n int) []segSnap {
	if len(segs) == 0 || len(segs) >= n {
		return segs
	}

	parts := (n + len(segs) - 1) / len(segs)

	var out []segSnap

	for _, s := range segs {
		size := max((len(s.groups)+parts-1)/parts, 1)

		for lo := 0; lo < len(s.groups); lo += size {
			cut := s
			cut.groups = s.groups[lo:min(lo+size, len(s.groups))]
			cut.first = s.first + lo
			out = append(out, cut)
		}
	}

	return out
}

// countSegments adds to ex the segments read and skipped by the units segs
// (read: one of its parts read a row group). read gives the row groups that
// unit i read.
func countSegments(segs []segSnap, read func(i int) int, ex *Explain) {
	for i := 0; i < len(segs); {
		start, groups := i, 0

		for ; i < len(segs) && segs[i].r == segs[start].r; i++ {
			groups += read(i)
		}

		if groups > 0 {
			ex.SegmentsRead++
		} else {
			ex.SegmentsSkipped++
		}
	}
}

// runPool calls do for 0..n-1 with at most workers goroutines (at least one:
// zero workers would block the first send forever). The first error wins.
func runPool[T any](ctx context.Context, workers, n int, do func(i int) (T, error)) ([]T, error) {
	workers = max(workers, 1)
	out := make([]T, n)
	errs := make([]error, n)
	jobs := make(chan int)

	var wg sync.WaitGroup

	for range min(workers, n) {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for i := range jobs {
				out[i], errs[i] = do(i)
			}
		}()
	}

	for i := range n {
		select {
		case jobs <- i:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()

			return nil, ctx.Err()
		}
	}

	close(jobs)
	wg.Wait()

	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	return out, nil
}

// merge joins the parts into the final top-k rows, with the totals.
func merge(q *query.Query, parts []part) ([]row, int, Explain) {
	var (
		top   = newTopK(q)
		total int
		ex    Explain
	)

	for _, p := range parts {
		for _, r := range p.rows {
			top.add(r)
		}

		total += p.total
		ex.add(p.ex)
	}

	return top.sorted(), total, ex
}

// evalCands matches the candidate entries of an id or index plan, or the
// memtable entries of a scan.
func (c *Collection) evalCands(ctx context.Context, q *query.Query, src source, cur query.Pos, hasCur bool) (part, error) {
	var p part

	top := newTopK(q)
	useCache := src.plan == "id"
	keys := readKeys(q, perPaths(q))

	for i, cd := range src.cands {
		if i&63 == 0 {
			if err := prio.Step(ctx, 64); err != nil {
				return part{}, err
			}
		}

		p.ex.RowsRead++

		doc, m, err := c.docOf(cd.e, useCache, &p.ex, keys)
		if err != nil {
			return part{}, err
		}

		if m == nil || !q.Match(m) {
			continue
		}

		p.total++

		pos := query.Pos{Keys: q.SortKeys(m), ID: cd.id, Seq: cd.e.seq}

		if hasCur && q.Cmp(pos, cur) <= 0 {
			continue
		}

		var keys []string

		if q.Per != nil {
			keys = perKeys(query.Elements(m, q.Per.Field, q.IsTime(q.Per.Field)))
		}

		top.add(row{Pos: pos, doc: doc, v: cd.e.v, keys: keys})
	}

	p.rows = top.sorted()

	return p, nil
}

// docOf returns the document of e and its decoded form. m is nil when the
// document is not an object. useCache keeps the decoded forms of recent ids.
// keys, when set, are the only top-level fields the read needs: m holds
// those, and the rest of the document is skipped, not decoded.
func (c *Collection) docOf(e *entry, useCache bool, ex *Explain, keys []string) (json.RawMessage, map[string]any, error) {
	if useCache {
		if hit, ok := c.docs.get(e); ok {
			ex.CacheHits++

			return hit.raw, hit.m, nil
		}
	}

	doc, err := e.raw()
	if err != nil {
		return nil, nil, err
	}

	ex.RawFetched++

	if keys != nil && !useCache {
		m, err := jsondoc.Pick(doc, keys)
		if err != nil {
			return doc, nil, nil
		}

		return doc, m, nil
	}

	m, err := query.Decode(doc)
	if err != nil {
		return doc, nil, nil
	}

	if useCache {
		c.docs.put(cached{e: e, raw: doc, m: m})
	}

	return doc, m, nil
}

// readKeys are the top-level fields that a read of q needs from a document:
// the paths of where (with the hidden ones), of sort, and more. It is nil
// when the read needs the whole document ($elemMatch).
func readKeys(q *query.Query, more []string) []string {
	if q.NeedsDoc() {
		return nil
	}

	seen := map[string]bool{}
	keys := []string{}

	add := func(path string) {
		top, _, _ := strings.Cut(path, ".")

		if !seen[top] {
			seen[top] = true
			keys = append(keys, top)
		}
	}

	for _, p := range q.Paths() {
		add(p)
	}

	for _, s := range q.Sort {
		add(s.Path)
	}

	for _, p := range more {
		add(p)
	}

	return keys
}

func perPaths(q *query.Query) []string {
	if q.Per == nil {
		return nil
	}

	return []string{q.Per.Field}
}

// segScan is the state of one segment scan: the paths of the groups read,
// the index of each path in them, and the top-k.
type segScan struct {
	q      *query.Query
	r      segment.Reader
	paths  []string
	at     map[string]int
	where  []int
	sorted []int
	cur    query.Pos
	hasCur bool
	top    *topK
	p      part

	// perAt is the path index of q.Per.Field (per mode).
	perAt int

	// memo keeps the values met by path index (memo.go); cands is the
	// buffer of match.
	memo  []*valueMemo
	cands [][]query.Value
}

// scanSegment reads one segment. A row group that its live bits, zone maps
// or bloom filters rule out is never read. In a group that is read, the
// columns of the where and sort paths are read, and _raw only for the rows
// that match.
func (c *Collection) scanSegment(ctx context.Context, q *query.Query, s segSnap, cur query.Pos, hasCur bool) (part, error) {
	bounds := c.hideBounds(c.clock())
	conds := q.Indexable()
	lacking := lacksOne(s.r, q.Required())
	q = visibleQuery(q, s, bounds)
	sc := newSegScan(q, s.r, cur, hasCur)
	inOrder := s.r.InsertionOrder()
	countable := len(q.Sort) == 0 && !hasCur && !q.NeedsDoc()

	// Rows come in insertion order (but in a segment ordered by
	// cluster_by): with no sort, once the top-k holds its rows no later
	// row of the segment enters it, so a page that does not count its
	// matches stops reading. In a segment ordered by cluster_by, a group
	// whose lowest seq comes after the page is skipped instead (past).
	// A capped count ("count": N) stops like a page with no count once the
	// count of every unit of the read is over N.
	pageOnly := len(q.Sort) == 0 && (!q.Count || q.CountUpTo > 0) && q.Per == nil
	whole := !q.HasWhere() || s.exact
	timeOnly := !whole && q.TimeOnly()

	shared := capOf(ctx)
	published := 0

	defer func() { shared.add(sc.p.total - published) }()

	for k, g := range s.groups {
		gi := s.first + k

		if err := ctx.Err(); err != nil {
			return part{}, err
		}

		shared.add(sc.p.total - published)
		published = sc.p.total
		counted := !q.Count || shared.over()

		if lacking || liveIn(s.live, g) == 0 || pruned(s.r, gi, conds) || timePruned(q, s.r, gi, conds) {
			sc.p.ex.RowGroupsSkipped++

			continue
		}

		// Rows come in insertion order, so once the top-k is full no later
		// row of this segment enters it: a group whose rows all match only
		// adds its live rows to the total.
		beyond := q.CountOnly || len(q.Sort) == 0 && sc.top.full() && (inOrder || past(s.r, gi, sc.top))

		if countable && beyond && allVisible(s.r, gi, bounds) && (whole || timeOnly && timeCovered(q, s.r, gi, conds)) {
			sc.p.total += liveIn(s.live, g)
			sc.p.ex.RowGroupsSkipped++

			continue
		}

		if pageOnly && beyond && counted && inOrder {
			break
		}

		if pageOnly && beyond && counted {
			sc.p.ex.RowGroupsSkipped++

			continue
		}

		if err := prio.Step(ctx, int(g.Rows)); err != nil {
			return part{}, err
		}

		sc.p.ex.RowGroupsRead++

		rows, err := s.r.ReadGroup(gi, sc.paths)
		if err != nil {
			return part{}, err
		}

		for i := range g.Rows {
			abs := g.Start + i

			if !isLive(s.live, abs) {
				continue
			}

			if err := sc.row(rows, i, abs); err != nil {
				return part{}, err
			}
		}
	}

	sc.p.rows = sc.top.sorted()

	return sc.p, nil
}

// visibleQuery is q without its hidden conditions when every row group of
// the segment with live rows is wholly visible (inside the retention, the
// TTL and the expiry): most segments of a collection with a retention.
func visibleQuery(q *query.Query, s segSnap, bounds []hideBound) *query.Query {
	if len(bounds) == 0 {
		return q
	}

	for k, g := range s.groups {
		if liveIn(s.live, g) > 0 && !allVisible(s.r, s.first+k, bounds) {
			return q
		}
	}

	return q.Visible()
}

// newSegScan lists the paths to read: the where paths, then the sort paths
// that are not already there.
func newSegScan(q *query.Query, r segment.Reader, cur query.Pos, hasCur bool) *segScan {
	sc := &segScan{q: q, r: r, at: map[string]int{}, cur: cur, hasCur: hasCur, top: newTopK(q)}

	for _, p := range q.Paths() {
		sc.where = append(sc.where, sc.index(p))
	}

	for _, s := range q.Sort {
		sc.sorted = append(sc.sorted, sc.index(s.Path))
	}

	if q.Per != nil {
		sc.perAt = sc.index(q.Per.Field)
	}

	sc.paths = make([]string, len(sc.at))

	for p, i := range sc.at {
		sc.paths[i] = p
	}

	return sc
}

func (sc *segScan) index(path string) int {
	if i, ok := sc.at[path]; ok {
		return i
	}

	sc.at[path] = len(sc.at)

	return sc.at[path]
}

// past tells if no row of group gi can enter the full top of a page with no
// sort: its lowest seq comes after the last row of the page.
func past(r segment.Reader, gi int, top *topK) bool {
	lo, _, ok := r.SeqRange(gi)

	return ok && !top.wants(query.Pos{Seq: lo})
}

// rowState is one row of a read group. The raw document is fetched only when
// a cell cannot answer.
type rowState struct {
	sc   *segScan
	row  int
	rows segment.GroupRows
	i    int
	doc  json.RawMessage
	m    map[string]any
}

// row matches one live row of a read group, and keeps it in the top-k when it
// matches and comes after the cursor. abs is the row in the segment, i its
// index in the group.
func (sc *segScan) row(rows segment.GroupRows, i, abs int) error {
	sc.p.ex.RowsRead++

	st := &rowState{sc: sc, row: abs, rows: rows, i: i}

	matched, err := st.match()
	if err != nil || !matched {
		return err
	}

	sc.p.total++

	keys, err := st.keys()
	if err != nil {
		return err
	}

	pos := query.Pos{Keys: keys, ID: rows.IDs[i], Seq: rows.Seqs[i]}

	if sc.hasCur && sc.q.Cmp(pos, sc.cur) <= 0 {
		return nil
	}

	var per []string

	if sc.q.Per != nil {
		if per, err = st.perKeys(); err != nil {
			return err
		}
	}

	if !sc.top.wantsKeys(pos, per) {
		return nil
	}

	sc.top.add(row{Pos: pos, doc: st.doc, v: rows.Vs[i], lazy: st.doc == nil, seg: sc.r, at: abs, keys: per})

	return nil
}

// match runs where on the column values, and on the document for a row
// whose column cannot answer.
func (st *rowState) match() (bool, error) {
	known := !st.sc.q.NeedsDoc()

	if known && len(st.sc.where) == 1 {
		if matched, ok := st.sc.matchOne(st.rows.Cells[st.sc.where[0]].At(st.i)); ok {
			return matched, nil
		}
	}

	if len(st.sc.cands) != len(st.sc.where) {
		st.sc.cands = make([][]query.Value, len(st.sc.where))
	}

	cands := st.sc.cands

	for slot, at := range st.sc.where {
		if !known {
			break
		}

		cell := st.rows.Cells[at].At(st.i)

		if !cell.Known {
			known = false

			break
		}

		_, cands[slot] = st.sc.values(at, cell, st.sc.q.IsTime(st.sc.paths[at]))
		cands[slot] = query.TextID(st.sc.paths[at], cands[slot])
	}

	if known {
		return st.sc.q.MatchCols(cands), nil
	}

	if err := st.decode(); err != nil {
		return false, err
	}

	return st.m != nil && st.sc.q.Match(st.m), nil
}

// perKeys are the per keys of the row: from its cell, or from the document
// when the cell cannot answer.
func (st *rowState) perKeys() ([]string, error) {
	q := st.sc.q
	isTime := q.IsTime(q.Per.Field)

	if cell := st.rows.Cells[st.sc.perAt].At(st.i); cell.Known {
		elems, _ := st.sc.values(st.sc.perAt, cell, isTime)

		return perKeys(elems), nil
	}

	if err := st.decode(); err != nil {
		return nil, err
	}

	return perKeys(query.Elements(st.m, q.Per.Field, isTime)), nil
}

// keys are the sort keys of the row: from its cells, or from the document
// for a sort path whose cell cannot answer.
func (st *rowState) keys() ([]query.Value, error) {
	q := st.sc.q
	elems := make([][]query.Value, len(q.Sort))

	for j, s := range q.Sort {
		cell := st.rows.Cells[st.sc.sorted[j]].At(st.i)

		if cell.Known {
			elems[j], _ = st.sc.values(st.sc.sorted[j], cell, q.IsTime(s.Path))

			continue
		}

		if err := st.decode(); err != nil {
			return nil, err
		}

		elems[j] = query.Elements(st.m, s.Path, q.IsTime(s.Path))
	}

	return q.SortKeysOf(elems), nil
}

// document is the raw document of the row, which the output needs.
func (st *rowState) document() (json.RawMessage, error) {
	if st.doc != nil {
		return st.doc, nil
	}

	raw, err := st.sc.r.Raw(st.row)
	if err != nil {
		return nil, err
	}

	st.sc.p.ex.RawFetched++
	st.doc = raw

	return raw, nil
}

// decode reads the document and its decoded form once.
func (st *rowState) decode() error {
	if st.m != nil {
		return nil
	}

	doc, err := st.document()
	if err != nil {
		return err
	}

	m, err := query.Decode(doc)
	if err != nil {
		return nil
	}

	st.m = m

	return nil
}

// cellValues returns the elements of a known cell and its candidates: the
// elements, and for an array the whole array too, as the matcher sees it.
func cellValues(c segment.Cell, isTime bool) (elems, cands []query.Value) {
	if !c.List && len(c.Vals) == 1 {
		elems = []query.Value{query.FromJSON(rawOf(c.Vals[0]), isTime)}

		return elems, elems
	}

	raws := make([]any, len(c.Vals))
	elems = make([]query.Value, len(c.Vals))

	for i, s := range c.Vals {
		raws[i] = rawOf(s)
		elems[i] = query.FromJSON(raws[i], isTime)
	}

	if !c.List {
		return elems, elems
	}

	return elems, append(slices.Clone(elems), query.FromJSON(raws, false))
}

// rawOf is the decoded JSON value of a scalar, as Decode gives it.
func rawOf(s segment.Scalar) any {
	switch s.Kind {
	case segment.ScalarNumber:
		return s.Num
	case segment.ScalarBool:
		return s.Bool
	}

	return s.Str
}

// maxZoneOffset is the largest UTC offset of an RFC 3339 time. The zone of a
// string column is its lexical min, which is the earliest wall clock, not the
// earliest instant: the instant is at most this much before it.
const maxZoneOffset = 14 * time.Hour

// allVisible tells if no row of the group can be hidden by a bound (TTL,
// expires_field, retention), from the zone map of each bound path. It is
// false whenever the zone cannot prove it.
func allVisible(r segment.Reader, g int, bounds []hideBound) bool {
	for _, b := range bounds {
		col, ok := r.ColumnOf(b.path)
		if !ok || col.Mixed {
			return false
		}

		zone, ok := r.Zone(g, b.path)
		if !ok {
			return false
		}

		if zone.Empty {
			continue
		}

		switch zone.Kind {
		case segment.ScalarString:
			wall, ok := wallClock(zone.Lo.Str)

			if !ok || !wall.Add(-maxZoneOffset).After(b.cutoff) {
				return false
			}
		case segment.ScalarNumber:
			if zone.Lo.Num <= float64(b.cutoff.Unix()) {
				return false
			}
		default:
			return false
		}
	}

	return true
}

// wallClock reads the date and time of an RFC 3339 string, without its
// offset. The page index keeps only a prefix of long strings (16 bytes), so a
// prefix is read too: it is never after the full value.
func wallClock(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02T15", "2006-01-02"} {
		if len(s) >= len(layout) {
			if t, err := time.Parse(layout, s[:len(layout)]); err == nil {
				return t, true
			}
		}
	}

	return time.Time{}, false
}

// lacksOne tells that no document of the segment can match: a field that
// the query needs (query.Required) is in none of them. A typo in a field
// name then reads nothing, where it read and decoded every document.
func lacksOne(r segment.Reader, required []string) bool {
	for _, path := range required {
		if r.Lacks(path) {
			return true
		}
	}

	return false
}

// pruned tells whether a row group cannot hold a row that matches the
// top-level conditions: by zone map or by bloom filter.
func pruned(r segment.Reader, g int, conds []query.Cond) bool {
	for _, cd := range conds {
		if zoneExcludes(r, g, cd) || bloomExcludes(r, g, cd) {
			return true
		}
	}

	return false
}

// zoneExcludes is true when no value of the zone can satisfy cd. Only number
// and string conditions are checked against the zone.
func zoneExcludes(r segment.Reader, g int, cd query.Cond) bool {
	if len(cd.Vals) == 0 {
		return false
	}

	zone, ok := r.Zone(g, cd.Path)

	if !ok {
		return false
	}

	kind, ok := condKind(cd)

	if !ok {
		return false
	}

	if zone.Empty {
		return true
	}

	if kind != zone.Kind {
		return false
	}

	switch cd.Op {
	case "eq", "in":
		for _, v := range cd.Vals {
			if !outside(zone, v) {
				return false
			}
		}

		return true
	case "gt":
		return cmpScalar(zone.Hi, cd.Vals[0]) <= 0
	case "gte":
		return cmpScalar(zone.Hi, cd.Vals[0]) < 0
	case "lt":
		return cmpScalar(zone.Lo, cd.Vals[0]) >= 0
	case "lte":
		return cmpScalar(zone.Lo, cd.Vals[0]) > 0
	}

	return false
}

// bloomExcludes is true when the bloom filter of the group rules out every
// value of an equality or an in condition.
func bloomExcludes(r segment.Reader, g int, cd query.Cond) bool {
	if cd.Op != "eq" && cd.Op != "in" {
		return false
	}

	if len(cd.Vals) == 0 {
		return false
	}

	for _, v := range cd.Vals {
		s, ok := scalarOfValue(v)

		if !ok {
			return false
		}

		may, known := r.Bloom(g, cd.Path, s)

		if !known || may {
			return false
		}
	}

	return true
}

func outside(z segment.Zone, v query.Value) bool {
	return cmpScalar(z.Lo, v) > 0 || cmpScalar(z.Hi, v) < 0
}

// cmpScalar compares a zone bound with a condition value of the same kind.
func cmpScalar(a segment.Scalar, v query.Value) int {
	if a.Kind == segment.ScalarString {
		return strings.Compare(a.Str, v.Str)
	}

	switch {
	case a.Num < v.Num:
		return -1
	case a.Num > v.Num:
		return 1
	}

	return 0
}

// condKind is the kind of the values of a condition, when they are all
// numbers or all strings. Other values are not compared with zones.
func condKind(cd query.Cond) (segment.ScalarKind, bool) {
	kind := segment.ScalarKind(0)

	for _, v := range cd.Vals {
		s, ok := scalarOfValue(v)

		if !ok || (kind != 0 && s.Kind != kind) {
			return 0, false
		}

		kind = s.Kind
	}

	return kind, kind != 0
}

func scalarOfValue(v query.Value) (segment.Scalar, bool) {
	switch v.Kind {
	case query.Number:
		return segment.Scalar{Kind: segment.ScalarNumber, Num: v.Num}, true
	case query.String:
		return segment.Scalar{Kind: segment.ScalarString, Str: v.Str}, true
	}

	return segment.Scalar{}, false
}
