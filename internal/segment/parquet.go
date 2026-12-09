package segment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"

	"github.com/parquet-go/parquet-go"
	"github.com/parquet-go/parquet-go/compress"
	"github.com/parquet-go/parquet-go/compress/snappy"
)

const rowGroupRows = 1024

// PageBufferBytes is the size of a page of a column. The _raw column holds
// the documents, so a small page lets a get decode a few documents and not
// the 1024 of its row group; the other columns of a row group mostly fit in
// one page. Measured on fake NFS-e notes of 936 bytes (BenchmarkRawPages),
// with RawCodec: a get with a cold cache went from 179 µs (zstd, pages of
// 256 KiB) to 16 µs, a read of every row in order from 13.9 ms to 7.6 ms,
// and the segment from 286 to 484 bytes per document.
var PageBufferBytes = 32 << 10

// pageStep is how many rows go to the parquet writer in one call.
const pageStep = 8

// columnsKey is the file metadata key that holds the columns of the segment
// as JSON (Column). Readers look columns up by name through it.
const columnsKey = "ndb.columns"

// orderKey is the file metadata key set to "cluster" when the rows are not
// in insertion order (a compaction by cluster_by). A file without it is in
// insertion order.
const orderKey = "ndb.order"

// looseKey is the file metadata key that holds, as a JSON list, the paths
// that documents of the segment have and that are not columns: a value too
// large, a path that repeats in a document, or a path that the known schema
// of an encode does not have. With the key, a path that is no column, is
// not in the list and is not under one of them is in no document of the
// segment (see Lacks). A segment written before the key says nothing.
const looseKey = "ndb.loose"

// metaColumns are written for every segment, before the document columns.
var metaColumns = []Column{
	{Name: "_id", Type: "string"},
	{Name: "_v", Type: "int"},
	{Name: "_seq", Type: "int"},
	{Name: "_tx", Type: "int"},
	{Name: "_del", Type: "bool"},
	{Name: "_raw", Type: "string"},
	{Name: "_rest", Type: "string"},
}

type parquetWriter struct{}

// Rows is a source of rows that can be read more than once: encoding reads
// it twice (first the columns, then the values), so a segment is never held
// in memory, only one row group of it.
type Rows func(fn func(Row) error) error

// RowsOf is the source of rows already in memory.
func RowsOf(rows []Row) Rows {
	return func(fn func(Row) error) error {
		for _, r := range rows {
			if err := fn(r); err != nil {
				return err
			}
		}

		return nil
	}
}

func (parquetWriter) Encode(rows []Row, indexed []string) ([]byte, Info, error) {
	var buf bytes.Buffer

	info, err := encodeTo(&buf, RowsOf(rows), indexed, nil)
	if err != nil {
		return nil, Info{}, err
	}

	return buf.Bytes(), info, nil
}

// Schema is the columns of a segment, known before its rows are read.
type Schema struct {
	columns []column
	has     map[string]bool

	// closed is set for rows the schema was not made from (a seal with the
	// columns of the last segment): a path that is not a column is then
	// ErrSchemaDrift too, so a new field gets its column.
	closed bool
}

// Closed is s for rows that it was not made from: the next documents of a
// collection, written with the columns of its last segment. A document
// with a path that is not a column then stops the encode (ErrSchemaDrift),
// and the caller infers the columns.
func (s *Schema) Closed() *Schema {
	return &Schema{columns: s.columns, has: s.has, closed: true}
}

// drifts tells whether a row with these cells and bad paths cannot be
// written with s as an encode that infers would write it: a path of s that
// is not a column in this row (too large, repeated), or, when s is closed,
// a path that s does not have.
func (s *Schema) drifts(cells map[string]cell, bad []string) bool {
	for _, p := range bad {
		if s.has[p] {
			return true
		}
	}

	if !s.closed {
		return false
	}

	for p := range cells {
		if !s.has[p] && !reserved[p] {
			return true
		}
	}

	return false
}

// ErrSchemaDrift is the error of an encode with a Schema that met a value
// whose kind is not the kind of its column. The caller encodes again
// without a Schema.
var ErrSchemaDrift = errors.New("segment: a value does not have the kind of its column")

// MergedSchema is the columns of a segment made of the rows of readers,
// when every reader has the same columns, each of one kind: the merged
// segment then has those columns too, and encodeTo does not read each
// document once more to find them (infer). A column of a path that repeats
// in a document is in no reader, so it is not in the merged segment. ok is
// false when the readers differ, a column has two kinds, or a reader does
// not tell its columns.
func MergedSchema(readers ...Reader) (*Schema, bool) {
	var first map[string]Column

	for i, rd := range readers {
		r, ok := rd.(*parquetReader)
		if !ok || r.columns == nil {
			return nil, false
		}

		if i == 0 {
			first = r.columns

			continue
		}

		if len(r.columns) != len(first) {
			return nil, false
		}

		for name, c := range r.columns {
			if first[name] != c {
				return nil, false
			}
		}
	}

	if first == nil {
		return nil, false
	}

	kinds := make(map[string]kind, len(kindNames))

	for k, name := range kindNames {
		kinds[name] = k
	}

	columns := make([]column, 0, len(first))
	has := make(map[string]bool, len(first))

	for name, c := range first {
		k, ok := kinds[c.Type]
		if !ok || c.Mixed {
			return nil, false
		}

		columns = append(columns, column{name: name, kind: k})
		has[name] = true
	}

	sort.Slice(columns, func(a, b int) bool { return columns[a].name < columns[b].name })

	return &Schema{columns: columns, has: has}, true
}

// encodeTo writes the segment of rows to w, one row group at a time. With
// known, the columns are not inferred: the rows are read once, and a value
// of another kind than its column is ErrSchemaDrift.
func encodeTo(w io.Writer, rows Rows, indexed []string, known *Schema) (Info, error) {
	var (
		columns []column
		n       int
		err     error
	)

	if known != nil {
		columns = known.columns
	} else if columns, n, err = infer(rows); err != nil {
		return Info{}, err
	}

	schema := buildSchema(columns)
	enc := newEncoder(schema, columns)
	info := Info{Rows: n, Columns: describe(columns)}

	meta, err := json.Marshal(info.Columns)
	if err != nil {
		return Info{}, err
	}

	pw := parquet.NewWriter(w, schema,
		parquet.Compression(ColumnCodec),
		parquet.MaxRowsPerRowGroup(rowGroupRows),
		parquet.PageBufferSize(PageBufferBytes),
		parquet.BloomFilters(bloomFilters(schema, indexed)...),
		parquet.KeyValueMetadata(columnsKey, string(meta)),
	)

	batch := make([]parquet.Row, 0, rowGroupRows)
	loose := looseOf(columns)

	var (
		lastSeq  uint64
		reorders bool
	)

	// The writer checks the page size after each call, so rows go in steps
	// of pageStep: a page of _raw can end every few documents.
	flush := func() error {
		for lo := 0; lo < len(batch); lo += pageStep {
			if _, err := pw.WriteRows(batch[lo:min(lo+pageStep, len(batch))]); err != nil {
				return err
			}
		}

		batch = batch[:0]

		return nil
	}

	err = rows(func(r Row) error {
		if !r.Del {
			reorders = reorders || r.Seq < lastSeq
			lastSeq = r.Seq
		}

		cells, bad, err := cellsOf(r)
		if err != nil {
			return err
		}

		row, fits, placed := enc.row(r, cells)

		loose.add(cells, bad, placed)

		if known != nil {
			if !fits || known.drifts(cells, bad) {
				return ErrSchemaDrift
			}

			info.Rows++
		}

		batch = append(batch, row)

		if len(batch) < rowGroupRows {
			return nil
		}

		return flush()
	})
	if err != nil {
		return Info{}, err
	}

	if err := flush(); err != nil {
		return Info{}, err
	}

	if reorders {
		pw.SetKeyValueMetadata(orderKey, "cluster")
	}

	pw.SetKeyValueMetadata(looseKey, loose.text())

	return info, pw.Close()
}

func describe(columns []column) []Column {
	out := append([]Column{}, metaColumns...)

	for _, c := range columns {
		out = append(out, Column{Name: c.name, Type: kindNames[c.kind], Mixed: c.mixed})
	}

	return out
}

// ColumnCodec compresses every column but _raw. A scan decompresses the
// columns of its filter in every row group it reads: with zstd that was a
// quarter of the CPU of a scan. Snappy reads a segment's columns 17%
// faster for a file 12% larger. Segments written with zstd stay readable,
// and a compaction rewrites them.
var ColumnCodec compress.Codec = &snappy.Codec{}

// RawCodec compresses the _raw column; nil is the codec of the file (zstd).
// Snappy decompresses several times faster than zstd: a document costs
// less CPU and more disk. Segments written with another codec stay readable
// (the codec is in the file, per column chunk).
var RawCodec compress.Codec = &snappy.Codec{}

func rawNode() parquet.Node {
	if RawCodec == nil {
		return parquet.String()
	}

	return parquet.Compressed(parquet.String(), RawCodec)
}

func buildSchema(columns []column) *parquet.Schema {
	group := parquet.Group{
		"_id":   parquet.String(),
		"_v":    parquet.Int(64),
		"_seq":  parquet.Int(64),
		"_tx":   parquet.Int(64),
		"_del":  parquet.Leaf(parquet.BooleanType),
		"_raw":  rawNode(),
		"_rest": parquet.Optional(parquet.String()),
	}

	for _, c := range columns {
		group[c.name] = nodeOf(c.kind)
	}

	return parquet.NewSchema("segment", group)
}

func nodeOf(k kind) parquet.Node {
	switch k {
	case kBool:
		return parquet.Optional(parquet.Leaf(parquet.BooleanType))
	case kInt:
		return parquet.Optional(parquet.Int(64))
	case kFloat:
		return parquet.Optional(parquet.Leaf(parquet.DoubleType))
	case kString, kJSON:
		return parquet.Optional(dictString())
	case kListBool:
		return parquet.Repeated(parquet.Leaf(parquet.BooleanType))
	case kListInt:
		return parquet.Repeated(parquet.Int(64))
	case kListFloat:
		return parquet.Repeated(parquet.Leaf(parquet.DoubleType))
	}

	return parquet.Repeated(dictString())
}

func dictString() parquet.Node {
	return parquet.Encoded(parquet.String(), &parquet.RLEDictionary)
}

func bloomFilters(schema *parquet.Schema, indexed []string) []parquet.BloomFilterColumn {
	var out []parquet.BloomFilterColumn

	for _, name := range indexed {
		if _, ok := schema.Lookup(name); ok {
			out = append(out, parquet.SplitBlockFilter(10, name))
		}
	}

	return out
}

// encoder builds parquet rows. Every leaf gets one value per row, and a
// null is a value with definition level 0.
type encoder struct {
	columns []column
	leaves  map[string]int
	n       int
}

func newEncoder(schema *parquet.Schema, columns []column) encoder {
	leaves := map[string]int{}

	for _, m := range metaColumns {
		leaf, _ := schema.Lookup(m.Name)
		leaves[m.Name] = leaf.ColumnIndex
	}

	for _, c := range columns {
		leaf, _ := schema.Lookup(c.name)
		leaves[c.name] = leaf.ColumnIndex
	}

	return encoder{columns: columns, leaves: leaves, n: len(leaves)}
}

// row is the parquet row of r. fits is false when a cell does not have the
// kind of its column (it goes to _rest). placed is how many cells have a
// column.
func (e encoder) row(r Row, cells map[string]cell) (out parquet.Row, fits bool, placed int) {
	vals := make([][]parquet.Value, e.n)

	vals[e.leaves["_id"]] = []parquet.Value{parquet.ValueOf(r.ID).Level(0, 0, e.leaves["_id"])}
	vals[e.leaves["_v"]] = []parquet.Value{parquet.ValueOf(int64(r.V)).Level(0, 0, e.leaves["_v"])}
	vals[e.leaves["_seq"]] = []parquet.Value{parquet.ValueOf(int64(r.Seq)).Level(0, 0, e.leaves["_seq"])}
	vals[e.leaves["_tx"]] = []parquet.Value{parquet.ValueOf(int64(r.Tx)).Level(0, 0, e.leaves["_tx"])}
	vals[e.leaves["_del"]] = []parquet.Value{parquet.ValueOf(r.Del).Level(0, 0, e.leaves["_del"])}
	vals[e.leaves["_raw"]] = []parquet.Value{parquet.ValueOf(string(r.Raw)).Level(0, 0, e.leaves["_raw"])}

	rest := map[string]json.RawMessage{}
	fits = true

	for _, c := range e.columns {
		idx := e.leaves[c.name]
		cl, ok := cells[c.name]

		if ok {
			placed++
		}

		switch {
		case !ok:
			vals[idx] = []parquet.Value{parquet.Value{}.Level(0, 0, idx)}
		case cl.k != c.kind:
			vals[idx] = []parquet.Value{parquet.Value{}.Level(0, 0, idx)}
			rest[c.name] = restJSON(cl)
			fits = false
		default:
			vals[idx] = valuesOf(cl, idx)
		}
	}

	vals[e.leaves["_rest"]] = []parquet.Value{restValue(rest, e.leaves["_rest"])}

	for _, v := range vals {
		out = append(out, v...)
	}

	return out, fits, placed
}

func valuesOf(cl cell, idx int) []parquet.Value {
	if list, ok := cl.v.([]any); ok {
		out := make([]parquet.Value, len(list))

		for i, x := range list {
			rep := 0

			if i > 0 {
				rep = 1
			}

			out[i] = parquet.ValueOf(x).Level(rep, 1, idx)
		}

		return out
	}

	return []parquet.Value{parquet.ValueOf(plain(cl.v)).Level(0, 1, idx)}
}

func plain(v any) any {
	if raw, ok := v.(json.RawMessage); ok {
		return string(raw)
	}

	return v
}

func restJSON(cl cell) json.RawMessage {
	if raw, ok := cl.v.(json.RawMessage); ok {
		return raw
	}

	b, _ := json.Marshal(cl.v)

	return b
}

func restValue(rest map[string]json.RawMessage, idx int) parquet.Value {
	if len(rest) == 0 {
		return parquet.Value{}.Level(0, 0, idx)
	}

	b, _ := json.Marshal(rest)

	return parquet.ValueOf(string(b)).Level(0, 1, idx)
}

type parquetReader struct {
	file *parquet.File

	// ra and size are the file itself, for seqFile: a second view of it
	// with a large read buffer, opened on the first RawSeq.
	ra      io.ReaderAt
	size    int64
	seqOnce sync.Once
	seq     *parquet.File

	// clustered is set when the rows are not in insertion order.
	clustered bool

	// loose are the paths of looseKey; looseKnown is set when the file has
	// the key (see Lacks).
	loose      map[string]bool
	looseKnown bool

	cols    readCols
	starts  []int
	n       int
	closer  io.Closer
	columns map[string]Column

	// zones and blooms keep the column index and the bloom filter of each
	// chunk read so far (chunkKey -> zoneCached, *memBloom).
	zones  sync.Map
	blooms sync.Map

	// seqs keeps the seq range of each row group read so far (group ->
	// seqRange).
	seqs sync.Map

	// pages keeps the first rows of the _raw pages of each group read so
	// far (group -> []int).
	pages sync.Map
}

type readCols struct {
	id, v, seq, tx, del, raw, rest int
}

// decode opens a segment file. The page index (zone maps) and the bloom
// filters are read on first use of each column chunk, not at open: a query
// reads those of the columns it filters on, and opening a segment (at
// start, or when a sleeping collection wakes) reads only the footer.
func decode(ra io.ReaderAt, size int64) (*parquetReader, error) {
	f, err := parquet.OpenFile(ra, size, parquet.SkipPageIndex(true), parquet.SkipBloomFilters(true))
	if err != nil {
		return nil, fmt.Errorf("segment: %w", err)
	}

	cols, err := leafIndexes(f.Schema())
	if err != nil {
		return nil, err
	}

	order, _ := f.Lookup(orderKey)
	r := &parquetReader{file: f, ra: ra, size: size, cols: cols, columns: readColumns(f), clustered: order == "cluster"}

	if text, ok := f.Lookup(looseKey); ok {
		r.loose, r.looseKnown = readLoose(text)
	}

	for _, rg := range f.RowGroups() {
		r.starts = append(r.starts, r.n)
		r.n += int(rg.NumRows())
	}

	return r, nil
}

func leafIndexes(s *parquet.Schema) (readCols, error) {
	var out readCols

	targets := map[string]*int{
		"_id": &out.id, "_v": &out.v, "_seq": &out.seq, "_tx": &out.tx, "_del": &out.del, "_raw": &out.raw, "_rest": &out.rest,
	}

	for name, dst := range targets {
		leaf, ok := s.Lookup(name)

		if !ok {
			return out, fmt.Errorf("segment: column %s missing", name)
		}

		*dst = leaf.ColumnIndex
	}

	return out, nil
}

// InsertionOrder tells if the rows are in insertion order: true but for a
// segment a compaction ordered by cluster_by.
func (r *parquetReader) InsertionOrder() bool {
	return !r.clustered
}

func (r *parquetReader) Len() int {
	return r.n
}

// Entries reads the metadata columns one column chunk at a time, so the
// documents are not decoded.
func (r *parquetReader) Entries(fn func(row int, rec Row) error) error {
	i := 0

	for g, rg := range r.file.RowGroups() {
		cols, err := r.metaOf(rg)
		if err != nil {
			return err
		}

		for k := range r.rowsIn(g) {
			rec := Row{
				ID:  string(cols.id[k].ByteArray()),
				V:   uint64(cols.v[k].Int64()),
				Seq: uint64(cols.seq[k].Int64()),
				Tx:  uint64(cols.tx[k].Int64()),
				Del: cols.del[k].Boolean(),
			}

			if err := fn(i, rec); err != nil {
				return err
			}

			i++
		}
	}

	return nil
}

// metaValues holds the values of the metadata columns of one row group.
type metaValues struct {
	id, v, seq, tx, del []parquet.Value
}

func (r *parquetReader) metaOf(rg parquet.RowGroup) (metaValues, error) {
	var (
		out metaValues
		err error
	)

	chunks := rg.ColumnChunks()

	if out.id, err = columnValues(chunks[r.cols.id]); err != nil {
		return out, err
	}

	if out.v, err = columnValues(chunks[r.cols.v]); err != nil {
		return out, err
	}

	if out.seq, err = columnValues(chunks[r.cols.seq]); err != nil {
		return out, err
	}

	if out.tx, err = columnValues(chunks[r.cols.tx]); err != nil {
		return out, err
	}

	if out.del, err = columnValues(chunks[r.cols.del]); err != nil {
		return out, err
	}

	return out, nil
}

// eachValue calls fn with every value of a column chunk, in order, with its
// index. A value is only valid during the call (byte arrays point into the
// page): fn copies what it keeps. A read of a group copies each value once,
// into what the caller keeps, instead of cloning all of them first.
func eachValue(chunk parquet.ColumnChunk, fn func(k int, v parquet.Value)) error {
	pages := chunk.Pages()

	defer pages.Close()

	bp := valueBufs.Get().(*[]parquet.Value)
	defer valueBufs.Put(bp)

	k := 0

	for {
		page, err := pages.ReadPage()

		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return err
		}

		buf := (*bp)[:min(page.NumValues(), int64(len(*bp)))]
		vr := page.Values()

		for {
			n, err := vr.ReadValues(buf)

			for _, v := range buf[:n] {
				fn(k, v)
				k++
			}

			if errors.Is(err, io.EOF) {
				break
			}

			if err != nil {
				return err
			}
		}
	}
}

// valueBufs are the read buffers of eachValue: one per read in flight, not
// one per page.
var valueBufs = sync.Pool{New: func() any {
	b := make([]parquet.Value, 1024)

	return &b
}}

// columnValues reads every value of a column chunk. The metadata columns are
// required, so each row gives one value.
func columnValues(chunk parquet.ColumnChunk) ([]parquet.Value, error) {
	var out []parquet.Value

	pages := chunk.Pages()

	defer pages.Close()

	for {
		page, err := pages.ReadPage()

		if errors.Is(err, io.EOF) {
			return out, nil
		}

		if err != nil {
			return nil, err
		}

		buf := make([]parquet.Value, page.NumValues())
		vr := page.Values()

		for {
			k, err := vr.ReadValues(buf)

			for _, v := range buf[:k] {
				out = append(out, v.Clone())
			}

			if errors.Is(err, io.EOF) {
				break
			}

			if err != nil {
				return nil, err
			}
		}
	}
}

// Raw returns the _raw value of one row. Only the page of the _raw column
// that holds the row is decoded (a page holds a few documents, see
// PageBufferBytes), and it is kept in the cache of the daemon
// (groupcache.go): a get decodes one small page, and reads of rows near each
// other cost one decode per page, even from many queries at once.
func (r *parquetReader) Raw(row int) ([]byte, error) {
	if row < 0 || row >= r.n {
		return nil, fmt.Errorf("segment: row %d out of range", row)
	}

	g := sort.Search(len(r.starts), func(j int) bool { return r.starts[j] > row }) - 1
	at := row - r.starts[g]
	starts := r.pageStarts(g)
	first := starts[sort.Search(len(starts), func(j int) bool { return starts[j] > at })-1]
	k := groupKey{r, g, first}

	raws, ok := groups.get(k)
	if !ok {
		var err error

		if raws, err = r.readPage(g, first, starts); err != nil {
			return nil, err
		}

		groups.put(k, raws)
	}

	return raws[at-first], nil
}

// seqReadBuffer is the read buffer of RawSeq: about the _raw bytes of one
// row group, so a group costs one or two reads of the file.
const seqReadBuffer = 1 << 20

// seqFile is the file with a read buffer of seqReadBuffer. nil when it
// cannot be opened: RawSeq then reads as Raw does.
func (r *parquetReader) seqFile() *parquet.File {
	r.seqOnce.Do(func() {
		f, err := parquet.OpenFile(r.ra, r.size, parquet.SkipPageIndex(true), parquet.SkipBloomFilters(true), parquet.ReadBufferSize(seqReadBuffer))
		if err == nil {
			r.seq = f
		}
	})

	return r.seq
}

// RawSeq returns a read of _raw for rows asked in row order, as a
// compaction asks them. It reads the column one row group at a time with a
// large buffer and keeps the documents of the current group: Raw reads and
// decodes page by page, a few reads of the file for each page. A row that
// is not in the current group or the next one is read with Raw, so rows
// asked out of order are right, only not faster. The read is for one
// goroutine.
func (r *parquetReader) RawSeq() func(row int) ([]byte, error) {
	cur := -1

	var raws [][]byte

	return func(row int) ([]byte, error) {
		if row < 0 || row >= r.n {
			return nil, fmt.Errorf("segment: row %d out of range", row)
		}

		g := sort.Search(len(r.starts), func(j int) bool { return r.starts[j] > row }) - 1

		if g != cur {
			f := r.seqFile()

			if f == nil || (cur != -1 && g != cur+1) {
				return r.Raw(row)
			}

			out := make([][]byte, 0, r.rowsIn(g))

			err := eachValue(f.RowGroups()[g].ColumnChunks()[r.cols.raw], func(_ int, v parquet.Value) {
				out = append(out, bytes.Clone(v.ByteArray()))
			})
			if err != nil {
				return nil, err
			}

			cur, raws = g, out
		}

		return raws[row-r.starts[g]], nil
	}
}

// pageStarts are the first rows of the pages of the _raw column of group g,
// from the offset index of the chunk, read once per group. A chunk with no
// offset index is one page.
func (r *parquetReader) pageStarts(g int) []int {
	if v, ok := r.pages.Load(g); ok {
		return v.([]int)
	}

	starts := []int{0}
	chunk := r.file.RowGroups()[g].ColumnChunks()[r.cols.raw]

	if fc, ok := chunk.(*parquet.FileColumnChunk); ok {
		idx, err := fc.OffsetIndex()

		if err == nil && idx.NumPages() > 1 {
			starts = make([]int, idx.NumPages())

			for p := range starts {
				starts[p] = int(idx.FirstRowIndex(p))
			}
		}
	}

	r.pages.Store(g, starts)

	return starts
}

// readPage decodes the page of the _raw column of group g that starts at
// row first (of the group). Only that page is read and decompressed.
func (r *parquetReader) readPage(g, first int, starts []int) ([][]byte, error) {
	if len(starts) == 1 {
		return r.readGroup(g)
	}

	pages := r.file.RowGroups()[g].ColumnChunks()[r.cols.raw].Pages()

	defer pages.Close()

	if err := pages.SeekToRow(int64(first)); err != nil {
		return nil, err
	}

	page, err := pages.ReadPage()
	if err != nil {
		return nil, err
	}

	defer parquet.Release(page)

	out := make([][]byte, 0, page.NumRows())
	buf := make([]parquet.Value, min(page.NumValues(), 256))
	vr := page.Values()

	for {
		n, err := vr.ReadValues(buf)

		for _, v := range buf[:n] {
			out = append(out, bytes.Clone(v.ByteArray()))
		}

		if errors.Is(err, io.EOF) {
			return out, nil
		}

		if err != nil {
			return nil, err
		}
	}
}

// readGroup decodes the _raw column of one row group. Only that column is
// read, so a row costs its group's raw bytes, not the other columns.
func (r *parquetReader) readGroup(g int) ([][]byte, error) {
	out := make([][]byte, 0, r.rowsIn(g))

	err := eachValue(r.file.RowGroups()[g].ColumnChunks()[r.cols.raw], func(_ int, v parquet.Value) {
		out = append(out, bytes.Clone(v.ByteArray()))
	})

	return out, err
}

func (r *parquetReader) rowsIn(g int) int {
	if g+1 < len(r.starts) {
		return r.starts[g+1] - r.starts[g]
	}

	return r.n - r.starts[g]
}

func (r *parquetReader) Close() error {
	groups.drop(r)
	cols.drop(r)

	if r.closer == nil {
		return nil
	}

	return r.closer.Close()
}
