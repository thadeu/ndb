package collection

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/thadeu/ndb/internal/agg"
	"github.com/thadeu/ndb/internal/prio"
	"github.com/thadeu/ndb/internal/query"
	"github.com/thadeu/ndb/internal/segment"
)

// Aggregate (plan §10.2, §11.3). The leading $match goes through the same
// planner as a find: an id or index plan gives candidate entries, a scan
// gives the memtable entries and the live rows of each segment (scan.go).
// Each unit (the candidates, one segment) fills its own group table on the
// bounded pool, and each table merges into the result when its unit ends
// (foldAgg); $first and $last compare positions, so the order of the merges
// does not change the answer.
//
// The row engine (candidates, memtable) reads the values of the group paths
// from the decoded document. The column engine (segments) reads only the
// columns of the where, sort and group paths, and falls back to _raw for a
// row whose cell cannot answer (null, missing, mixed types, objects). Both
// feed agg.Table.Add with the same values, so they give the same rows.

// SetGroupLimit sets the memory of the group tables of one aggregate, in
// bytes. Zero or less is the default (256 MiB).
func (c *Collection) SetGroupLimit(n int64) {
	c.groupLimit.Store(n)
}

// ParseAggregate parses an aggregate body with the collection time field.
func (c *Collection) ParseAggregate(body []byte) (*agg.Pipeline, error) {
	if err := c.checkAggRefs(body); err != nil {
		return nil, err
	}

	p, err := agg.Parse(body, agg.Options{TimeField: c.def.Time, ExpiresField: c.def.ExpiresField, Field: c.filterField})
	if err != nil {
		return nil, err
	}

	return p, c.hide(p.Query)
}

// aggPart is the result of one unit.
type aggPart struct {
	tbl     *agg.Table
	matched int
	ex      Explain
}

// Aggregate runs a pipeline. The answer is a Page: the rows are the output
// rows, Total is set with count: true.
func (c *Collection) Aggregate(ctx context.Context, p *agg.Pipeline) (Page, error) {
	if err := p.CheckCursor(); err != nil {
		return Page{}, err
	}

	part, plan, err := c.aggTable(ctx, p, c.budget())

	if overGroupLimit(err) && p.Passes() {
		rows, all, err := inPasses(p, func(k, i int) (aggPart, error) {
			part, pp, err := c.aggTable(ctx, p.Pass(k, i), c.budget())
			plan = pp

			return part, err
		})
		if err != nil {
			return Page{}, err
		}

		return finishPasses(p, rows, all, plan)
	}

	if err != nil {
		return Page{}, err
	}

	return finishAgg(p, part, plan)
}

// overGroupLimit tells if err is group_limit_exceeded.
func overGroupLimit(err error) bool {
	var qe *query.Error

	return errors.As(err, &qe) && qe.Code() == "group_limit_exceeded"
}

// inPasses runs the group stage in 2, 4, ... agg.MaxPasses hash passes,
// until every pass fits the group limit. run runs pass i of k. It gives
// the top rows of every pass, and their work.
func inPasses(p *agg.Pipeline, run func(k, i int) (aggPart, error)) ([]map[string]any, aggPart, error) {
	var err error

	for k := 2; k <= agg.MaxPasses; k *= 2 {
		var (
			rows []map[string]any
			all  aggPart
		)

		for i := range k {
			var part aggPart

			if part, err = run(k, i); err != nil {
				break
			}

			rows = append(rows, p.PassRows(part.tbl)...)
			all.matched = part.matched
			all.ex.add(part.ex)
		}

		if err == nil {
			all.ex.Passes = k

			return rows, all, nil
		}

		if !overGroupLimit(err) {
			return nil, aggPart{}, err
		}
	}

	return nil, aggPart{}, err
}

// finishPasses runs the stages after the group on the top rows of the
// passes.
func finishPasses(p *agg.Pipeline, rows []map[string]any, all aggPart, plan string) (Page, error) {
	res, err := p.FinishPasses(rows)
	if err != nil {
		return Page{}, err
	}

	return aggPage(p, res, all, plan), nil
}

// finishAgg runs the stages after the group stage on the merged table.
func finishAgg(p *agg.Pipeline, part aggPart, plan string) (Page, error) {
	res, err := p.FinishTable(part.tbl)
	if err != nil {
		return Page{}, err
	}

	return aggPage(p, res, part, plan), nil
}

// aggPage is the page of the result rows of an aggregate.
func aggPage(p *agg.Pipeline, res agg.Result, part aggPart, plan string) Page {
	page := Page{Rows: res.Rows, Next: res.Next, Plan: plan, Examined: part.ex.RowsRead}

	if p.Count {
		page.Total = &res.Total
	}

	if p.Explain {
		ex := part.ex
		ex.Plan, ex.RowsMatched = plan, part.matched
		page.Explain = &ex
	}

	return page
}

// budget is the memory budget of the group tables of one aggregate.
func (c *Collection) budget() *agg.Budget {
	limit := c.groupLimit.Load()

	if limit <= 0 {
		limit = defaultGroupLimit
	}

	return agg.NewBudget(limit)
}

// aggTable runs the group stage of p over the collection: one table with
// the groups of every unit, and the plan name.
func (c *Collection) aggTable(ctx context.Context, p *agg.Pipeline, budget *agg.Budget) (aggPart, string, error) {
	src := c.source(p.Query)

	defer src.release()

	segs := splitSegs(src.segs, c.scanWorkers)

	all, exs, err := foldAgg(ctx, c.scanWorkers, 1+len(segs), func(i int) (aggPart, error) {
		if i == 0 {
			return c.aggCands(ctx, p, src, budget)
		}

		return c.aggSegment(ctx, p, segs[i-1], budget)
	})
	if err != nil {
		return aggPart{}, "", err
	}

	countSegments(segs, func(i int) int { return exs[i+1].RowGroupsRead }, &exs[0])

	for _, ex := range exs {
		all.ex.add(ex)
	}

	return all, src.plan, nil
}

// foldAgg runs n units on workers goroutines and merges the table of each
// unit into one as soon as the unit ends: the groups it shares with the
// others give their memory back to the budget at once, so a query holds
// one table and the tables of the units still running, not n tables. It
// gives the explain of each unit.
func foldAgg(ctx context.Context, workers, n int, unit func(i int) (aggPart, error)) (aggPart, []Explain, error) {
	var (
		mu  sync.Mutex
		all aggPart
	)

	exs := make([]Explain, n)

	_, err := runPool(ctx, workers, n, func(i int) (struct{}, error) {
		part, err := unit(i)
		if err != nil {
			return struct{}{}, err
		}

		exs[i] = part.ex

		mu.Lock()
		defer mu.Unlock()

		all.matched += part.matched

		if all.tbl == nil {
			all.tbl = part.tbl

			return struct{}{}, nil
		}

		return struct{}{}, all.tbl.Merge(part.tbl)
	})

	return all, exs, err
}

// aggCands is the row engine: it matches the candidate entries and adds the
// documents that match.
func (c *Collection) aggCands(ctx context.Context, p *agg.Pipeline, src source, budget *agg.Budget) (aggPart, error) {
	part := aggPart{tbl: p.NewTable(budget)}
	q := p.Query
	keys := readKeys(q, append(p.Paths(), p.UnwindPaths()...))

	for i, cd := range src.cands {
		if i&63 == 0 {
			if err := prio.Step(ctx, 64); err != nil {
				return aggPart{}, err
			}
		}

		part.ex.RowsRead++

		_, m, err := c.docOf(cd.e, false, &part.ex, keys)
		if err != nil {
			return aggPart{}, err
		}

		if m == nil || !q.Match(m) {
			continue
		}

		part.matched++

		pos := query.Pos{Keys: q.SortKeys(m), ID: cd.id, Seq: cd.e.seq}

		if err := addRows(p, part.tbl, m, pos); err != nil {
			return aggPart{}, err
		}
	}

	return part, nil
}

// aggSegment is the column engine for one segment. It skips row groups like
// scanSegment does, and reads the where, sort and group columns of the rest.
func (c *Collection) aggSegment(ctx context.Context, p *agg.Pipeline, s segSnap, budget *agg.Budget) (aggPart, error) {
	q := p.Query
	conds := q.Indexable()
	lacking := lacksOne(s.r, q.Required())
	q = visibleQuery(q, s, c.hideBounds(c.clock()))
	sc := newSegScan(q, s.r, query.Pos{}, false)

	groupPaths := p.Paths()
	at := make([]int, len(groupPaths))

	for k, path := range groupPaths {
		at[k] = sc.index(path)
	}

	ua := unwindAt(p, sc)

	sc.paths = pathsByIndex(sc.at)

	part := aggPart{tbl: p.NewTable(budget)}
	vals := make([]query.Value, len(groupPaths))

	for k, g := range s.groups {
		gi := s.first + k

		if err := ctx.Err(); err != nil {
			return aggPart{}, err
		}

		if lacking || liveIn(s.live, g) == 0 || pruned(s.r, gi, conds) || timePruned(q, s.r, gi, conds) {
			part.ex.RowGroupsSkipped++

			continue
		}

		if err := prio.Step(ctx, int(g.Rows)); err != nil {
			return aggPart{}, err
		}

		part.ex.RowGroupsRead++

		read := s.r.ReadGroup

		if !p.NeedsPos() {
			read = func(gi int, paths []string) (segment.GroupRows, error) {
				return s.r.ReadCells(gi, paths, func(i int) bool { return isLive(s.live, g.Start+i) })
			}
		}

		rows, err := read(gi, sc.paths)
		if err != nil {
			return aggPart{}, err
		}

		for i := range g.Rows {
			abs := g.Start + i

			if !isLive(s.live, abs) {
				continue
			}

			part.ex.RowsRead++

			st := &rowState{sc: sc, row: abs, rows: rows, i: i}

			matched, err := st.match()
			if err != nil {
				return aggPart{}, err
			}

			if !matched {
				continue
			}

			part.matched++

			keys, err := st.keys()
			if err != nil {
				return aggPart{}, err
			}

			pos := query.Pos{Keys: keys, Seq: rows.Seqs[i]}

			if rows.IDs != nil {
				pos.ID = rows.IDs[i]
			}

			if ua.at >= 0 {
				done, err := ua.expand(p, st, at, groupPaths, vals, part.tbl, pos)
				if err != nil {
					return aggPart{}, err
				}

				if done {
					continue
				}
			}

			// An $unwind the column cannot answer reads the array from the
			// document.
			if p.Unwound() {
				if err := st.decode(); err != nil {
					return aggPart{}, err
				}

				if st.m == nil {
					continue
				}

				if err := addRows(p, part.tbl, st.m, pos); err != nil {
					return aggPart{}, err
				}

				continue
			}

			if err := fillValues(p, st, at, groupPaths, vals); err != nil {
				return aggPart{}, err
			}

			if err := part.tbl.Add(vals, pos); err != nil {
				return aggPart{}, err
			}
		}
	}

	part.ex.RawFetched += sc.p.ex.RawFetched

	return part, nil
}

// colUnwind is an $unwind that the column of its array expands: at is the
// index of the column (-1 for none), and in the group paths the indexes of
// the array path.
type colUnwind struct {
	path string
	at   int
	in   []int
}

func unwindAt(p *agg.Pipeline, sc *segScan) colUnwind {
	path, ok := p.UnwindColumn()

	if !ok {
		return colUnwind{at: -1}
	}

	u := colUnwind{path: path, at: sc.index(path)}

	for k, gp := range p.Paths() {
		if gp == path {
			u.in = append(u.in, k)
		}
	}

	return u
}

// expand adds the rows of the $unwind of one row from the cell of its
// array: one row per element, or one for a scalar. done is false when the
// cell cannot answer (missing, null, an empty array, objects); then the
// document answers.
func (u colUnwind) expand(p *agg.Pipeline, st *rowState, at []int, paths []string, vals []query.Value, tbl *agg.Table, pos query.Pos) (bool, error) {
	cell := st.rows.Cells[u.at].At(st.i)

	if !cell.Known || len(cell.Vals) == 0 {
		return false, nil
	}

	if err := fillValues(p, st, at, paths, vals); err != nil {
		return false, err
	}

	for elem, s := range cell.Vals {
		v := query.FromJSON(rawOf(s), p.IsTime(u.path))

		for _, k := range u.in {
			vals[k] = v
		}

		if err := tbl.AddElem(vals, pos, elem); err != nil {
			return false, err
		}
	}

	return true, nil
}

// addRows adds the document m to the table: one row, or the rows of the
// $unwind of the pipeline.
func addRows(p *agg.Pipeline, tbl *agg.Table, m map[string]any, pos query.Pos) error {
	if !p.Unwound() {
		return tbl.Add(p.Values(m), pos)
	}

	return p.Expand(m, func(vals []query.Value, elem int) error {
		return tbl.AddElem(vals, pos, elem)
	})
}

// pathsByIndex lists the paths of a path-to-index map in index order.
func pathsByIndex(at map[string]int) []string {
	paths := make([]string, len(at))

	for p, i := range at {
		paths[i] = p
	}

	return paths
}

// fillValues reads the group values of one row: from its cells, or from the
// document for a path whose cell cannot answer.
func fillValues(p *agg.Pipeline, st *rowState, at []int, paths []string, vals []query.Value) error {
	for k, path := range paths {
		cell := st.rows.Cells[at[k]].At(st.i)

		if cell.Known && st.sc.memoable(at[k], cell) {
			elems, _ := st.sc.values(at[k], cell, p.IsTime(path))
			vals[k] = elems[0]

			continue
		}

		if cell.Known {
			vals[k] = cellValue(cell, p.IsTime(path))

			continue
		}

		if err := st.decode(); err != nil {
			return err
		}

		vals[k] = agg.ValueOf(st.m, path, p.IsTime(path))
	}

	return nil
}

// cellValue is the value of a known cell, as agg.ValueOf gives it for the
// document: a scalar, or an array of the scalars of a list.
func cellValue(c segment.Cell, isTime bool) query.Value {
	if !c.List {
		return query.FromJSON(rawOf(c.Vals[0]), isTime)
	}

	raws := make([]any, len(c.Vals))

	for i, s := range c.Vals {
		raws[i] = rawOf(s)
	}

	return query.FromJSON(slices.Clone(raws), false)
}
