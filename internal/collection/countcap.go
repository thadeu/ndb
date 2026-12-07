package collection

import (
	"context"
	"sync/atomic"

	"github.com/thadeu/ndb/internal/query"
)

// countCap is the count of a capped count ("count": N) shared by the units
// of one read: the segments of a collection, and the collections of a
// pattern. A unit with a full page stops reading once the shared count is
// over N, so the count stops near N, not at the last match.
type countCap struct {
	q *query.Query
	n atomic.Int64
}

type countCapKey struct{}

// withCountCap gives ctx a shared count for q when q has a capped count,
// unless ctx has one already (a pattern shares one with its collections).
func withCountCap(ctx context.Context, q *query.Query) context.Context {
	if q.CountUpTo == 0 || capOf(ctx) != nil {
		return ctx
	}

	return context.WithValue(ctx, countCapKey{}, &countCap{q: q})
}

// capOf is the shared count of ctx, or nil.
func capOf(ctx context.Context) *countCap {
	c, _ := ctx.Value(countCapKey{}).(*countCap)

	return c
}

// add counts n more matches.
func (c *countCap) add(n int) {
	if c != nil && n != 0 {
		c.n.Add(int64(n))
	}
}

// over tells if the shared count is over the number of the count.
func (c *countCap) over() bool {
	return c != nil && c.q.CountOver(int(c.n.Load()))
}
