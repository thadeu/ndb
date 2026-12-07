package collection

import (
	"github.com/thadeu/ndb/internal/query"
	"github.com/thadeu/ndb/internal/segment"
)

// memoLimit is how many distinct strings a scan keeps for one path.
const memoLimit = 4096

// valueMemo keeps, for one path of a scan, the query values of the strings
// it met and, for a filter on that path alone, whether each one matches: a
// column of few values (a status, a code, a city) converts and matches each
// value once, not once a row. Numbers are not kept: they convert cheaply.
type valueMemo struct {
	vals  [2]map[string][]query.Value
	match map[string]bool

	hits, misses int
	off          bool
}

// on tells if the memo is still worth a lookup. A memo that is full and
// missed more than it hit is on a path of mostly distinct values (an
// email, an id): it turns off, so it costs no map lookup a row.
func (m *valueMemo) on() bool {
	full := len(m.vals[0]) >= memoLimit || len(m.vals[1]) >= memoLimit || len(m.match) >= memoLimit

	if !m.off && full && m.misses > m.hits {
		m.off = true
	}

	return !m.off
}

// memoOf is the memo of path index at.
func (sc *segScan) memoOf(at int) *valueMemo {
	for len(sc.memo) <= at {
		sc.memo = append(sc.memo, &valueMemo{})
	}

	return sc.memo[at]
}

// memoable tells if a cell of path index at can use the memo: one string,
// not of _id (whose candidates TextID rewrites), on a memo still on.
func (sc *segScan) memoable(at int, c segment.Cell) bool {
	ok := c.Known && !c.List && len(c.Vals) == 1 && c.Vals[0].Kind == segment.ScalarString

	return ok && sc.paths[at] != query.IDField && sc.memoOf(at).on()
}

// values is cellValues of a known cell of path index at, through the memo.
// The slices it returns are shared: the caller does not change them.
func (sc *segScan) values(at int, c segment.Cell, isTime bool) (elems, cands []query.Value) {
	if c.Known && !c.List && len(c.Vals) == 1 && c.Vals[0].Kind == segment.ScalarBool {
		v := boolValues[boolIndex(c.Vals[0].Bool)]

		return v, v
	}

	if !sc.memoable(at, c) {
		return cellValues(c, isTime)
	}

	m := sc.memoOf(at)
	vals := &m.vals[boolIndex(isTime)]
	key := c.Vals[0].Str

	if v, ok := (*vals)[key]; ok {
		m.hits++

		return v, v
	}

	m.misses++

	elems, cands = cellValues(c, isTime)

	if *vals == nil {
		*vals = map[string][]query.Value{}
	}

	if len(*vals) < memoLimit {
		(*vals)[key] = elems
	}

	return elems, cands
}

// matchOne runs a where on a single path for a known cell, through the
// memo. ok is false when the memo cannot answer the cell.
func (sc *segScan) matchOne(c segment.Cell) (matched, ok bool) {
	at := sc.where[0]

	if !sc.memoable(at, c) {
		return false, false
	}

	m := sc.memoOf(at)
	key := c.Vals[0].Str

	if v, hit := m.match[key]; hit {
		m.hits++

		return v, true
	}

	_, cands := sc.values(at, c, sc.q.IsTime(sc.paths[at]))
	matched = sc.q.MatchCols([][]query.Value{cands})

	if m.match == nil {
		m.match = map[string]bool{}
	}

	if len(m.match) < memoLimit {
		m.match[key] = matched
	}

	return matched, true
}

// boolValues are the values of a false and a true cell, shared by every
// row.
var boolValues = [2][]query.Value{
	{query.FromJSON(false, false)},
	{query.FromJSON(true, false)},
}

func boolIndex(b bool) int {
	if b {
		return 1
	}

	return 0
}
