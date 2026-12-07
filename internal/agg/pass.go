package agg

// Hash passes. A $group followed by $sort and $limit (the top n of a
// dashboard: the 20 biggest customers, the callers with the most calls)
// holds every group in memory, but answers n rows. When its group table is
// over the limit, the collection runs it again in k passes: pass i keeps
// only the groups whose key hashes to i (mod k), so it holds about 1/k of
// the groups, and gives its own top n. Two passes never hold the same
// group, so the top n of the tops of the passes is the answer. Each pass
// reads the documents again: k passes cost k reads for 1/k of the memory.

// MaxPasses is the most passes of one aggregate: 16 passes hold about a
// sixteenth of the groups.
const MaxPasses = 16

// Passes tells if the pipeline can run in passes: its group stage is
// followed by $sort and $limit.
func (p *Pipeline) Passes() bool {
	return p.group != nil && len(p.post) >= 2 && p.post[0].name == "$sort" && p.post[1].name == "$limit"
}

// Pass is the pipeline of pass i of k: its tables keep only the groups of
// that pass.
func (p *Pipeline) Pass(k, i int) *Pipeline {
	cp := *p
	cp.passes, cp.pass = k, i

	return &cp
}

// PassRows is the top n of the table of one pass.
func (p *Pipeline) PassRows(t *Table) []map[string]any {
	return t.top(p.post[0], p.post[1].n)
}

// FinishPasses is FinishTable on the rows of every pass.
func (p *Pipeline) FinishPasses(rows []map[string]any) (Result, error) {
	rows = p.post[1].apply(p.post[0].apply(rows))

	return p.finishFrom(rows, 2)
}

// inPass tells if the group of key belongs to the pass of the pipeline
// (FNV-1a of the key, mod the passes).
func (p *Pipeline) inPass(key []byte) bool {
	if p.passes <= 1 {
		return true
	}

	h := uint64(14695981039346656037)

	for _, b := range key {
		h ^= uint64(b)
		h *= 1099511628211
	}

	return h%uint64(p.passes) == uint64(p.pass)
}
