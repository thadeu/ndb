package collection

import (
	"math"

	"github.com/thadeu/ndb/internal/query"
)

// memSpan is the earliest and latest instant of the time field over the
// documents written to the memtable since the collection opened (the WAL
// replay included). It only grows: a delete or a seal leaves it, so it may
// be wider than the data, never narrower. bad: a document had no time.
type memSpan struct {
	lo, hi int64
	set    bool
	bad    bool
}

func (s *memSpan) add(vals []query.Value) {
	if len(vals) == 0 {
		s.bad = true

		return
	}

	for _, v := range vals {
		if v.Kind != query.Time {
			s.bad = true

			return
		}

		if !s.set {
			s.lo, s.hi, s.set = v.Int, v.Int, true

			continue
		}

		s.lo, s.hi = min(s.lo, v.Int), max(s.hi, v.Int)
	}
}

// TimeSpan is the earliest and latest instant of the time field over the
// documents of the collection, in unix nanoseconds: a pattern read leaves
// out a collection (a partition) that no time condition allows, and reads
// a sort by time in the order of the spans. ok is false with no time field
// or a document without a time value. A collection with no document has
// lo > hi.
func (c *Collection) TimeSpan() (lo, hi int64, ok bool) {
	if c.def.Time == "" {
		return 0, 0, false
	}

	c.mu.RLock()
	mem := c.mem
	held := c.holdSegments()
	c.mu.RUnlock()

	defer releaseAll(held)

	if mem.bad {
		return 0, 0, false
	}

	lo, hi = int64(math.MaxInt64), int64(math.MinInt64)

	if mem.set {
		lo, hi = mem.lo, mem.hi
	}

	for _, r := range held {
		zones := r.timeZones(c.def.Time)

		if zones == nil {
			return 0, 0, false
		}

		for _, z := range zones {
			if !z.ok {
				return 0, 0, false
			}

			if z.lo <= z.hi {
				lo, hi = min(lo, z.lo), max(hi, z.hi)
			}
		}
	}

	return lo, hi, true
}
