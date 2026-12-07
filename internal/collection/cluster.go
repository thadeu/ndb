package collection

import (
	"cmp"
	"slices"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/query"
	"github.com/thadeu/ndb/internal/segment"
)

// cluster_by: a compaction writes the kept rows ordered by the fields of
// cluster_by, then by insertion, instead of in insertion order. The rows of
// one tenant then sit in a few row groups, and the zone maps of the field
// skip the rest: a read of one tenant opens 1 row group, not 150. The
// segment marks it is not in insertion order (segment InsertionOrder), and
// the reads that rely on that order (a page with no sort that stops early,
// the count of whole groups, Snapshot.Each) do not take that shortcut on it.

// SetClusterBy takes the cluster_by of def; the next compaction applies it.
func (c *Collection) SetClusterBy(def catalog.Def) {
	fields := def.ClusterFields()

	c.cluster.Store(&fields)
}

func (c *Collection) clusterFields() []string {
	if f := c.cluster.Load(); f != nil {
		return *f
	}

	return nil
}

// clusterLive orders the live rows of the plan by the cluster fields, then
// by insertion. It reads the columns of the fields, and a document only for
// a row whose cell cannot answer. The first element of an array is its key.
func (c *Collection) clusterLive(plan *compactPlan) error {
	fields := c.clusterFields()

	if len(fields) == 0 || len(plan.live) < 2 {
		return nil
	}

	keys := make([][]query.Value, len(plan.live))
	at := map[*segRef][]int32{}

	for i, lr := range plan.live {
		rows := at[lr.r]

		if rows == nil {
			rows = make([]int32, lr.r.Len())

			for k := range rows {
				rows[k] = -1
			}

			at[lr.r] = rows
		}

		rows[lr.row] = int32(i)
	}

	for _, r := range plan.run {
		if err := c.clusterKeys(r, at[r], fields, keys); err != nil {
			return err
		}
	}

	order := make([]int, len(plan.live))

	for i := range order {
		order[i] = i
	}

	slices.SortStableFunc(order, func(a, b int) int {
		for k := range fields {
			if d := query.Compare(keys[a][k], keys[b][k]); d != 0 {
				return d
			}
		}

		return cmp.Compare(plan.live[a].seq, plan.live[b].seq)
	})

	sorted := make([]liveRow, len(order))

	for i, k := range order {
		sorted[i] = plan.live[k]
	}

	plan.live = sorted

	return nil
}

// clusterKeys reads the cluster keys of the rows of r that the plan keeps:
// rows maps a row of r to its place in the plan (-1 for none).
func (c *Collection) clusterKeys(r *segRef, rows []int32, fields []string, keys [][]query.Value) error {
	if rows == nil {
		return nil
	}

	for gi, g := range r.Groups() {
		if c.seal.stopping() {
			return errStopped
		}

		if !slices.ContainsFunc(rows[g.Start:g.Start+g.Rows], func(i int32) bool { return i >= 0 }) {
			continue
		}

		cells, err := r.ReadGroup(gi, fields)
		if err != nil {
			return err
		}

		for i := range g.Rows {
			idx := rows[g.Start+i]

			if idx < 0 {
				continue
			}

			key, err := c.clusterKey(r, g.Start+i, cells.Cells, i, fields)
			if err != nil {
				return err
			}

			keys[idx] = key
		}
	}

	return nil
}

func (c *Collection) clusterKey(r *segRef, row int, cols []*segment.Col, i int, fields []string) ([]query.Value, error) {
	key := make([]query.Value, len(fields))

	var doc map[string]any

	for k, f := range fields {
		isTime := f == c.def.Time
		cell := cols[k].At(i)

		if cell.Known && len(cell.Vals) > 0 {
			key[k] = query.FromJSON(rawOf(cell.Vals[0]), isTime)

			continue
		}

		if doc == nil {
			raw, err := r.Raw(row)
			if err != nil {
				return nil, err
			}

			if doc, err = query.Decode(raw); err != nil {
				doc = map[string]any{}
			}
		}

		if vals := query.Elements(doc, f, isTime); len(vals) > 0 {
			key[k] = vals[0]
		}
	}

	return key, nil
}
