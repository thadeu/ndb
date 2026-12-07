package segment

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/encoding"
)

// Column reads for a scan (plan §11.2). A scan reads only the columns of the
// paths it names, and a row group can be skipped with its zone map or bloom
// filter. A cell that the column cannot answer is not guessed: the caller
// reads _raw for that row.

// Group is one row group: rows Start to Start+Rows-1 of the segment.
type Group struct {
	Start int
	Rows  int
}

// ScalarKind is the type of a Scalar.
type ScalarKind uint8

const (
	ScalarBool ScalarKind = iota + 1
	ScalarNumber
	ScalarString
)

// Scalar is one value of a column. Numbers are float64: the query compares
// numbers as float64 too.
type Scalar struct {
	Kind ScalarKind
	Num  float64
	Str  string
	Bool bool
}

// Zone is the lowest and highest value of a column in one row group. Empty
// is set when the group holds no value of the column.
type Zone struct {
	Kind   ScalarKind
	Lo, Hi Scalar
	Empty  bool
}

// Cell is the value of one path in one row. Known is false when the column
// cannot answer the row. List is set for an array of scalars, whose elements
// are in Vals.
type Cell struct {
	Known bool
	List  bool
	Vals  []Scalar
}

// GroupRows holds the id and insertion position of every row of a row group,
// and the cells of the requested paths: Cells[path].At(row).
type GroupRows struct {
	IDs   []string
	Seqs  []uint64
	Vs    []uint64
	Cells []*Col
}

// Col is the cells of one path in one row group, in a compact form: the
// distinct scalars of the column, and for each row the index of its scalar
// (-1 when the column does not answer the row). A list column keeps its
// cells whole; a cell read from _rest is kept apart. A Col is never changed
// once read, so the column cache shares it between reads.
type Col struct {
	vals  []Scalar
	idx   []int32
	cells []Cell
	rest  map[int32]Cell
}

// At is the cell of row i.
func (c *Col) At(i int) Cell {
	if c.rest != nil {
		if cell, ok := c.rest[int32(i)]; ok {
			return cell
		}
	}

	if c.cells != nil {
		if i < len(c.cells) {
			return c.cells[i]
		}

		return Cell{}
	}

	if i >= len(c.idx) || c.idx[i] < 0 {
		return Cell{}
	}

	k := c.idx[i]

	return Cell{Known: true, Vals: c.vals[k : k+1 : k+1]}
}

// bytes is about what the Col holds in memory.
func (c *Col) bytes() int64 {
	size := int64(96 + 4*len(c.idx) + 40*len(c.vals) + 32*len(c.cells) + 80*len(c.rest))

	for _, s := range c.vals {
		size += int64(len(s.Str))
	}

	for _, cell := range c.cells {
		size += int64(40 * len(cell.Vals))
	}

	return size
}

// Groups lists the row groups in row order.
func (r *parquetReader) Groups() []Group {
	out := make([]Group, len(r.starts))

	for g := range out {
		out[g] = Group{Start: r.starts[g], Rows: r.rowsIn(g)}
	}

	return out
}

// ColumnOf returns the column of a document path. A path that is not a
// column in this segment has values only in _raw.
func (r *parquetReader) ColumnOf(path string) (Column, bool) {
	c, ok := r.columns[path]

	return c, ok
}

// Zone returns the lowest and highest number or string of a column in one
// row group, from the page index. ok is false when the stats cannot be used:
// a mixed column, a bool or json column, or no page index.
func (r *parquetReader) Zone(group int, path string) (Zone, bool) {
	col, ok := r.columns[path]

	if !ok || col.Mixed || !zoneType(col.Type) {
		return Zone{}, false
	}

	k := chunkKey{group, path}

	if z, ok := r.zones.Load(k); ok {
		zc := z.(zoneCached)

		return zc.z, zc.ok
	}

	z, ok := r.readZone(group, path)
	r.zones.Store(k, zoneCached{z, ok})

	return z, ok
}

// SeqRange reads the bounds of _seq in one row group, from its column
// index, and keeps them. lo is a lower bound: the tombstones at the start
// of a segment hold seq 0.
func (r *parquetReader) SeqRange(group int) (lo, hi uint64, ok bool) {
	if s, ok := r.seqs.Load(group); ok {
		sr := s.(seqRange)

		return sr.lo, sr.hi, sr.ok
	}

	sr := r.readSeqRange(group)
	r.seqs.Store(group, sr)

	return sr.lo, sr.hi, sr.ok
}

type seqRange struct {
	lo, hi uint64
	ok     bool
}

func (r *parquetReader) readSeqRange(group int) seqRange {
	rgs := r.file.RowGroups()

	if group < 0 || group >= len(rgs) {
		return seqRange{}
	}

	idx, err := rgs[group].ColumnChunks()[r.cols.seq].ColumnIndex()
	if err != nil || idx.NumPages() == 0 {
		return seqRange{}
	}

	var out seqRange

	for p := range idx.NumPages() {
		if idx.NullPage(p) {
			continue
		}

		lo, hi := uint64(idx.MinValue(p).Int64()), uint64(idx.MaxValue(p).Int64())

		if !out.ok || lo < out.lo {
			out.lo = lo
		}

		if !out.ok || hi > out.hi {
			out.hi = hi
		}

		out.ok = true
	}

	return out
}

// readZone reads the column index of one chunk. It is read on first use
// (the file opens without its page index) and kept by Zone: the chunks that
// parquet-go gives are copies, so its own cache does not last.
func (r *parquetReader) readZone(group int, path string) (Zone, bool) {
	chunk, err := r.chunkOf(group, path)
	if err != nil {
		return Zone{}, false
	}

	idx, err := chunk.ColumnIndex()
	if err != nil || idx.NumPages() == 0 {
		return Zone{}, false
	}

	return zoneOf(idx, chunk.Type().Kind()), true
}

// chunkKey is one column chunk: a row group and a path.
type chunkKey struct {
	group int
	path  string
}

type zoneCached struct {
	z  Zone
	ok bool
}

func zoneType(t string) bool {
	switch strings.TrimPrefix(t, "list<") {
	case "int", "float", "string":
		return true
	}

	return false
}

// zoneOf folds the page bounds into one zone. A page with only nulls adds
// nothing.
func zoneOf(idx parquet.ColumnIndex, kind parquet.Kind) Zone {
	z := Zone{Kind: ScalarString}

	if kind == parquet.Int64 || kind == parquet.Double {
		z.Kind = ScalarNumber
	}

	seen := false

	for p := 0; p < idx.NumPages(); p++ {
		if idx.NullPage(p) {
			continue
		}

		lo, hi := scalarOf(idx.MinValue(p), kind), scalarOf(idx.MaxValue(p), kind)

		if !seen {
			z.Lo, z.Hi, seen = lo, hi, true

			continue
		}

		if less(lo, z.Lo) {
			z.Lo = lo
		}

		if less(z.Hi, hi) {
			z.Hi = hi
		}
	}

	z.Empty = !seen

	return z
}

func less(a, b Scalar) bool {
	if a.Kind == ScalarString {
		return a.Str < b.Str
	}

	return a.Num < b.Num
}

// Bloom tells whether the filter of a column in one row group may hold v.
// known is false when there is no usable filter (no index on the path, a
// mixed column, or a value the filter cannot hash), and then the group must
// be read.
func (r *parquetReader) Bloom(group int, path string, v Scalar) (may, known bool) {
	col, ok := r.columns[path]

	if !ok || col.Mixed {
		return true, false
	}

	probe, ok := probeOf(col.Type, v)

	if !ok {
		return true, false
	}

	bf := r.bloomOf(group, path)

	if bf == nil {
		return true, false
	}

	return bf.Check(probe), true
}

// probeOf is the bloom probe of v for a column of type t. A number that is
// not an integer cannot equal an int column, so it has no probe but is known
// to be absent; that case returns ok with a false probe.
func probeOf(t string, v Scalar) (parquet.Value, bool) {
	base := strings.TrimPrefix(t, "list<")
	base = strings.TrimSuffix(base, ">")

	switch {
	case v.Kind == ScalarNumber && base == "int":
		if v.Num != math.Trunc(v.Num) || math.Abs(v.Num) > 1<<53 {
			return parquet.Value{}, false
		}

		return parquet.ValueOf(int64(v.Num)), true
	case v.Kind == ScalarNumber && base == "float":
		return parquet.ValueOf(v.Num), true
	case v.Kind == ScalarString && base == "string":
		return parquet.ValueOf(v.Str), true
	}

	return parquet.Value{}, false
}

// ReadGroup reads the ids, positions and cells of paths for one row group.
// Only the chunks of the paths and of _id, _seq, _v and _rest are read.
func (r *parquetReader) ReadGroup(group int, paths []string) (GroupRows, error) {
	return r.readRows(group, paths, true, nil)
}

// ReadCells is ReadGroup without the ids and the versions (IDs and Vs are
// nil): a read that only counts or groups rows, with no row order to keep,
// does not decode an id string for each row. keep, when set, tells the
// rows (in the group) whose cells the caller reads: with no column cache,
// the others stay unknown, so a filter that keeps one row in seven builds
// one cell in seven. The caller reads only the kept rows.
func (r *parquetReader) ReadCells(group int, paths []string, keep func(row int) bool) (GroupRows, error) {
	return r.readRows(group, paths, false, keep)
}

func (r *parquetReader) readRows(group int, paths []string, ids bool, keep func(int) bool) (GroupRows, error) {
	rg := r.file.RowGroups()[group]
	chunks := rg.ColumnChunks()

	n := int(rg.NumRows())

	out := GroupRows{
		Seqs:  make([]uint64, n),
		Cells: make([]*Col, len(paths)),
	}

	reads := []error{eachValue(chunks[r.cols.seq], func(k int, v parquet.Value) { out.Seqs[k] = uint64(v.Int64()) })}

	if ids {
		out.IDs, out.Vs = make([]string, n), make([]uint64, n)

		reads = append(reads,
			eachValue(chunks[r.cols.id], func(k int, v parquet.Value) { out.IDs[k] = string(v.ByteArray()) }),
			eachValue(chunks[r.cols.v], func(k int, v parquet.Value) { out.Vs[k] = uint64(v.Int64()) }),
		)
	}

	if err := errors.Join(reads...); err != nil {
		return GroupRows{}, err
	}

	rest := &restReader{chunk: chunks[r.cols.rest], n: n}

	for i, p := range paths {
		col, err := r.colOf(rg, group, p, n, keep, rest)
		if err != nil {
			return GroupRows{}, err
		}

		out.Cells[i] = col
	}

	return out, nil
}

// colOf is the Col of one path in a row group: from the column cache, or
// read and then kept there. A read for the cache reads every row, so the
// Col answers any later read of the group.
func (r *parquetReader) colOf(rg parquet.RowGroup, group int, path string, n int, keep func(int) bool, rest *restReader) (*Col, error) {
	k := colKey{r: r, g: group, path: path}

	if col, ok := cols.get(k); ok {
		return col, nil
	}

	cache := ColumnCacheBytes > 0

	if cache {
		keep = nil
	}

	col, err := r.cellsOf(rg, path, n, keep)
	if err != nil {
		return nil, err
	}

	if err := rest.fill(col, path, n, keep); err != nil {
		return nil, err
	}

	if cache {
		cols.put(k, col)
	}

	return col, nil
}

// restReader reads the _rest column of a row group once, on first need.
type restReader struct {
	chunk parquet.ColumnChunk
	n     int
	rows  [][]byte
	read  bool
}

// fill sets the kept cells of col that its column did not answer from
// _rest, where a conflicting kind of a path goes. _rest is read only when
// such a cell exists.
func (rr *restReader) fill(col *Col, path string, n int, keep func(int) bool) error {
	for k := range n {
		if (keep != nil && !keep(k)) || col.At(k).Known {
			continue
		}

		if !rr.read {
			rows, err := restRows(rr.chunk, rr.n)
			if err != nil {
				return err
			}

			rr.rows, rr.read = rows, true
		}

		if rr.rows[k] == nil {
			continue
		}

		if cell := restCell(rr.rows[k], path); cell.Known {
			if col.rest == nil {
				col.rest = map[int32]Cell{}
			}

			col.rest[int32(k)] = cell
		}
	}

	return nil
}

// cellsOf reads the cells of one path. A path with no column in the
// segment has no known cell.
func (r *parquetReader) cellsOf(rg parquet.RowGroup, path string, n int, keep func(int) bool) (*Col, error) {
	col, ok := r.columns[path]

	if !ok || col.Type == "json" {
		return &Col{}, nil
	}

	leaf, found := r.file.Schema().Lookup(path)

	if !found {
		return &Col{}, nil
	}

	chunk := rg.ColumnChunks()[leaf.ColumnIndex]

	if strings.HasPrefix(col.Type, "list<") {
		cells := make([]Cell, n)

		if err := fillList(cells, chunk, keep); err != nil {
			return nil, err
		}

		return &Col{cells: cells}, nil
	}

	return fillPlain(chunk, n, keep)
}

// fillList groups the values of a list column chunk by row: a value with
// repetition level 0 starts a row. A null (definition level 0) adds nothing,
// so the row stays unknown.
func fillList(cells []Cell, chunk parquet.ColumnChunk, keep func(int) bool) error {
	row := -1
	intern := map[string]string{}

	return eachValue(chunk, func(_ int, v parquet.Value) {
		if v.RepetitionLevel() == 0 {
			row++
		}

		if v.DefinitionLevel() == 0 || row < 0 || row >= len(cells) || (keep != nil && !keep(row)) {
			return
		}

		cells[row].Known = true
		cells[row].List = true
		cells[row].Vals = append(cells[row].Vals, internScalar(v, intern))
	})
}

// fillPlain reads a column with one value a row, a page at a time, into a
// Col. A page with a dictionary adds the dictionary to the Col once and
// gives each row the index of its value: no parquet.Value and no string is
// made for a row. A page of plain numbers is read from its array. Any
// other page (booleans) is read value by value.
func fillPlain(chunk parquet.ColumnChunk, n int, keep func(int) bool) (*Col, error) {
	pages := chunk.Pages()

	defer pages.Close()

	f := plainFill{col: &Col{idx: make([]int32, n)}, keep: keep}

	for i := range f.col.idx {
		f.col.idx[i] = -1
	}

	for {
		page, err := pages.ReadPage()

		if errors.Is(err, io.EOF) {
			return f.col, nil
		}

		if err != nil {
			return nil, err
		}

		if !f.page(page) {
			if err := f.values(page); err != nil {
				return nil, err
			}
		}

		f.row += int(page.NumRows())
	}
}

// plainFill is the state of fillPlain across the pages of one chunk.
type plainFill struct {
	col  *Col
	keep func(int) bool
	row  int

	dict     parquet.Dictionary
	dictBase int32
	seen     map[Scalar]int32
}

// wants tells if row r (in the group) is kept, so a value is made only
// for a kept row.
func (f *plainFill) wants(r int) bool {
	return r < len(f.col.idx) && (f.keep == nil || f.keep(r))
}

// add appends a scalar to the Col and gives it to row r.
func (f *plainFill) add(r int, s Scalar) {
	f.col.idx[r] = int32(len(f.col.vals))
	f.col.vals = append(f.col.vals, s)
}

// page fills the rows of one page from its arrays. ok is false when the
// page is of a kind it does not read; nothing was filled then.
func (f *plainFill) page(page parquet.Page) bool {
	defs := page.DefinitionLevels()
	data := page.Data()
	n := int(page.NumRows())

	present := n

	if len(defs) > 0 {
		present = 0

		for _, d := range defs {
			if d > 0 {
				present++
			}
		}
	}

	var at func(k, r int)

	switch dict := page.Dictionary(); {
	case dict != nil && data.Kind() == encoding.Int32:
		idx := data.Int32()

		if len(idx) != present {
			return false
		}

		base, size := f.dictOf(dict), int32(dict.Len())

		at = func(k, r int) {
			if i := idx[k]; i >= 0 && i < size {
				f.col.idx[r] = base + i
			}
		}
	case dict == nil && data.Kind() == encoding.Int64:
		nums := data.Int64()

		if len(nums) != present {
			return false
		}

		at = func(k, r int) { f.add(r, Scalar{Kind: ScalarNumber, Num: float64(nums[k])}) }
	case dict == nil && data.Kind() == encoding.Double:
		nums := data.Double()

		if len(nums) != present {
			return false
		}

		at = func(k, r int) { f.add(r, Scalar{Kind: ScalarNumber, Num: nums[k]}) }
	default:
		return false
	}

	k := 0

	for j := range n {
		if len(defs) > 0 && defs[j] == 0 {
			continue
		}

		if f.wants(f.row + j) {
			at(k, f.row+j)
		}

		k++
	}

	return true
}

// dictOf adds the scalars of a dictionary to the Col, once for the chunk
// (its pages share one dictionary), and gives the index of the first.
func (f *plainFill) dictOf(dict parquet.Dictionary) int32 {
	if dict == f.dict {
		return f.dictBase
	}

	kind := dict.Type().Kind()
	f.dict, f.dictBase = dict, int32(len(f.col.vals))

	for i := range dict.Len() {
		f.col.vals = append(f.col.vals, scalarOf(dict.Index(int32(i)), kind))
	}

	return f.dictBase
}

// values fills the rows of one page value by value. A string or a bool is
// added to the Col once.
func (f *plainFill) values(page parquet.Page) error {
	if f.seen == nil {
		f.seen = map[Scalar]int32{}
	}

	bp := valueBufs.Get().(*[]parquet.Value)
	defer valueBufs.Put(bp)

	buf := (*bp)[:min(page.NumValues(), int64(len(*bp)))]
	vr := page.Values()
	r := f.row

	for {
		n, err := vr.ReadValues(buf)

		for _, v := range buf[:n] {
			if v.DefinitionLevel() > 0 && f.wants(r) {
				f.addValue(r, scalarOf(v, v.Kind()))
			}

			r++
		}

		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return err
		}
	}
}

func (f *plainFill) addValue(r int, s Scalar) {
	if s.Kind == ScalarNumber {
		f.add(r, s)

		return
	}

	if i, ok := f.seen[s]; ok {
		f.col.idx[r] = i

		return
	}

	f.add(r, s)

	if len(f.seen) < internLimit {
		f.seen[s] = f.col.idx[r]
	}
}

// internLimit is how many distinct strings one chunk shares: a column of
// few values (a status, a type) makes one string per value, not per row.
const internLimit = 4096

// internScalar is scalarOf, with the strings of the chunk shared.
func internScalar(v parquet.Value, intern map[string]string) Scalar {
	k := v.Kind()

	if k == parquet.Boolean || k == parquet.Int64 || k == parquet.Double {
		return scalarOf(v, k)
	}

	b := v.ByteArray()

	if s, ok := intern[string(b)]; ok {
		return Scalar{Kind: ScalarString, Str: s}
	}

	s := string(b)

	if len(intern) < internLimit {
		intern[s] = s
	}

	return Scalar{Kind: ScalarString, Str: s}
}

// restRows returns the _rest JSON of each row, nil when the row has none.
func restRows(chunk parquet.ColumnChunk, n int) ([][]byte, error) {
	out := make([][]byte, n)

	err := eachValue(chunk, func(k int, v parquet.Value) {
		if k < n && v.DefinitionLevel() > 0 {
			out[k] = bytes.Clone(v.ByteArray())
		}
	})

	return out, err
}

// restCell reads the value of path from one row's _rest object. Only scalars
// and arrays of scalars are cells; anything else is left unknown.
func restCell(rest []byte, path string) Cell {
	var m map[string]json.RawMessage

	if json.Unmarshal(rest, &m) != nil {
		return Cell{}
	}

	raw, ok := m[path]

	if !ok {
		return Cell{}
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var v any

	if dec.Decode(&v) != nil {
		return Cell{}
	}

	if arr, ok := v.([]any); ok {
		return listCell(arr)
	}

	s, ok := scalarAny(v)

	if !ok {
		return Cell{}
	}

	return Cell{Known: true, Vals: []Scalar{s}}
}

func listCell(arr []any) Cell {
	if len(arr) == 0 {
		return Cell{}
	}

	vals := make([]Scalar, len(arr))

	for i, x := range arr {
		s, ok := scalarAny(x)

		if !ok {
			return Cell{}
		}

		vals[i] = s
	}

	return Cell{Known: true, List: true, Vals: vals}
}

func scalarAny(v any) (Scalar, bool) {
	switch x := v.(type) {
	case bool:
		return Scalar{Kind: ScalarBool, Bool: x}, true
	case string:
		return Scalar{Kind: ScalarString, Str: x}, true
	case json.Number:
		f, err := x.Float64()

		return Scalar{Kind: ScalarNumber, Num: f}, err == nil
	}

	return Scalar{}, false
}

// scalarOf converts a parquet value of physical kind k.
func scalarOf(v parquet.Value, k parquet.Kind) Scalar {
	switch k {
	case parquet.Boolean:
		return Scalar{Kind: ScalarBool, Bool: v.Boolean()}
	case parquet.Int64:
		return Scalar{Kind: ScalarNumber, Num: float64(v.Int64())}
	case parquet.Double:
		return Scalar{Kind: ScalarNumber, Num: v.Double()}
	}

	return Scalar{Kind: ScalarString, Str: string(v.ByteArray())}
}

// bloomOf is the bloom filter of one chunk, read into memory on first use
// and kept (nil when the chunk has none).
func (r *parquetReader) bloomOf(group int, path string) *memBloom {
	k := chunkKey{group, path}

	if bf, ok := r.blooms.Load(k); ok {
		return bf.(*memBloom)
	}

	var bf *memBloom

	if chunk, err := r.chunkOf(group, path); err == nil {
		if fb := chunk.BloomFilter(); fb != nil {
			bf = loadBloom(fb)
		}
	}

	r.blooms.Store(k, bf)

	return bf
}

// chunkOf is the column chunk of a document path in one row group.
func (r *parquetReader) chunkOf(group int, path string) (parquet.ColumnChunk, error) {
	leaf, ok := r.file.Schema().Lookup(path)

	if !ok {
		return nil, errors.New("segment: no column " + path)
	}

	return r.file.RowGroups()[group].ColumnChunks()[leaf.ColumnIndex], nil
}

// readColumns maps the document columns of a file by name. A file without
// the metadata key, from before zone maps, has no columns: every path is then
// read from _raw.
func readColumns(f *parquet.File) map[string]Column {
	raw, ok := f.Lookup(columnsKey)

	if !ok {
		return nil
	}

	var cols []Column

	if json.Unmarshal([]byte(raw), &cols) != nil {
		return nil
	}

	out := make(map[string]Column, len(cols))

	for _, c := range cols {
		if !reserved[c.Name] {
			out[c.Name] = c
		}
	}

	return out
}
