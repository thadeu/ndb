package segment_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/parquet-go/parquet-go/compress/snappy"
	"github.com/parquet-go/parquet-go/compress/zstd"
	"github.com/thadeu/ndb/internal/segment"
)

// scanRows makes n live rows. "n" is the row number, "status" is "closed"
// on every third row, "tag" is a number except on row 5, where it is a string
// (a type conflict), and "tags" is a two-element list on even rows.
func scanRows(n int) []segment.Row {
	rows := make([]segment.Row, n)

	for i := range rows {
		status := "open"

		if i%3 == 0 {
			status = "closed"
		}

		tag := fmt.Sprintf(`%d`, i)

		if i == 5 {
			tag = `"five"`
		}

		tags := ""

		if i%2 == 0 {
			tags = fmt.Sprintf(`,"tags":["even","r%d"]`, i)
		}

		raw := fmt.Sprintf(`{"id":"r%d","n":%d,"status":%q,"tag":%s%s}`, i, i, status, tag, tags)

		rows[i] = segment.Row{ID: fmt.Sprintf("r%d", i), V: 1, Seq: uint64(i + 1), Tx: 1, Raw: []byte(raw)}
	}

	return rows
}

func openReader(t *testing.T, rows []segment.Row, indexed ...string) segment.Reader {
	t.Helper()

	data, _ := encode(t, rows, indexed...)

	r, err := segment.Decode(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func TestGroupsAndColumnInfo(t *testing.T) {
	r := openReader(t, scanRows(2500), "status")

	want := []segment.Group{{Start: 0, Rows: 1024}, {Start: 1024, Rows: 1024}, {Start: 2048, Rows: 452}}

	if got := r.Groups(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}

	if c, ok := r.ColumnOf("n"); !ok || c.Type != "int" || c.Mixed {
		t.Fatalf("n = %+v %v", c, ok)
	}

	if c, ok := r.ColumnOf("tag"); !ok || c.Type != "int" || !c.Mixed {
		t.Fatalf("tag = %+v %v, want mixed", c, ok)
	}

	if _, ok := r.ColumnOf("missing"); ok {
		t.Fatal("missing path must not be a column")
	}
}

func TestZoneMapsPerGroup(t *testing.T) {
	r := openReader(t, scanRows(2500), "status")

	z, ok := r.Zone(0, "n")

	if !ok || z.Lo.Num != 0 || z.Hi.Num != 1023 {
		t.Fatalf("zone 0 n = %+v %v", z, ok)
	}

	z, ok = r.Zone(2, "n")

	if !ok || z.Lo.Num != 2048 || z.Hi.Num != 2499 {
		t.Fatalf("zone 2 n = %+v %v", z, ok)
	}

	if _, ok := r.Zone(0, "tag"); ok {
		t.Fatal("a mixed column has no usable zone")
	}
}

func TestBloomPerGroup(t *testing.T) {
	r := openReader(t, scanRows(2500), "status")

	if may, known := r.Bloom(0, "status", segment.Scalar{Kind: segment.ScalarString, Str: "closed"}); !known || !may {
		t.Fatalf("closed in group 0: may %v known %v", may, known)
	}

	if may, known := r.Bloom(0, "status", segment.Scalar{Kind: segment.ScalarString, Str: "never"}); !known || may {
		t.Fatalf("never in group 0: may %v known %v", may, known)
	}

	if _, known := r.Bloom(0, "n", segment.Scalar{Kind: segment.ScalarNumber, Num: 3}); known {
		t.Fatal("a column without a filter is not known")
	}
}

// TestReadsAZstdSegment checks that a segment written before the columns
// moved to snappy still reads.
func TestReadsAZstdSegment(t *testing.T) {
	segment.ColumnCodec = &zstd.Codec{}
	r := openReader(t, scanRows(20), "status")
	segment.ColumnCodec = &snappy.Codec{}

	g, err := r.ReadGroup(0, []string{"n"})
	if err != nil {
		t.Fatal(err)
	}

	if g.IDs[3] != "r3" || g.Cells[0].At(3).Vals[0].Num != 3 {
		t.Fatalf("row 3 = %s %+v", g.IDs[3], g.Cells[0].At(3))
	}
}

// TestCellsOfEveryPageKind checks the cells of plain columns against the
// documents: dictionary strings, unique strings over several pages, ints,
// floats, bools, missing values, and a keep that skips rows.
func TestCellsOfEveryPageKind(t *testing.T) {
	var rows []segment.Row

	for i := range 3000 {
		doc := fmt.Sprintf(`{"id":"r%d","u":"user-%05d-%s","f":%d.5,"b":%v`, i, i, strings.Repeat("x", 40), i, i%2 == 0)

		if i%7 != 0 {
			doc += fmt.Sprintf(`,"s":"v%d"`, i%5)
		}

		if i%11 != 0 {
			doc += fmt.Sprintf(`,"n":%d`, i*3)
		}

		rows = append(rows, row(fmt.Sprintf("r%d", i), uint64(i+1), doc+"}"))
	}

	paths := []string{"s", "u", "n", "f", "b"}

	want := func(i int, path string) (segment.Scalar, bool) {
		switch path {
		case "s":
			return segment.Scalar{Kind: segment.ScalarString, Str: fmt.Sprintf("v%d", i%5)}, i%7 != 0
		case "u":
			return segment.Scalar{Kind: segment.ScalarString, Str: fmt.Sprintf("user-%05d-%s", i, strings.Repeat("x", 40))}, true
		case "n":
			return segment.Scalar{Kind: segment.ScalarNumber, Num: float64(i * 3)}, i%11 != 0
		case "f":
			return segment.Scalar{Kind: segment.ScalarNumber, Num: float64(i) + 0.5}, true
		}

		return segment.Scalar{Kind: segment.ScalarBool, Bool: i%2 == 0}, true
	}

	keep := func(k int) bool { return k%3 != 1 }

	for _, cache := range []int64{0, 64 << 20} {
		segment.ColumnCacheBytes = cache
		r := openReader(t, rows)

		checkCells(t, r, paths, want, keep, cache > 0)
	}

	segment.ColumnCacheBytes = 64 << 20
}

// checkCells reads each group whole and with keep. With no column cache,
// a row that keep skips stays unknown; with it, the cached column answers
// every row.
func checkCells(t *testing.T, r segment.Reader, paths []string, want func(int, string) (segment.Scalar, bool), keep func(int) bool, cached bool) {
	t.Helper()

	for g, grp := range r.Groups() {
		all, err := r.ReadGroup(g, paths)
		if err != nil {
			t.Fatal(err)
		}

		kept, err := r.ReadCells(g, paths, keep)
		if err != nil {
			t.Fatal(err)
		}

		for p, path := range paths {
			for k := range grp.Rows {
				s, known := want(grp.Start+k, path)

				for _, c := range []struct {
					cell  segment.Cell
					known bool
				}{{all.Cells[p].At(k), known}, {kept.Cells[p].At(k), known && (cached || keep(k))}} {
					if c.cell.Known != c.known || c.known && (c.cell.List || len(c.cell.Vals) != 1 || c.cell.Vals[0] != s) {
						t.Fatalf("row %d %s = %+v, want %+v known %v", grp.Start+k, path, c.cell, s, c.known)
					}
				}
			}
		}
	}
}

// TestColumnCacheSharesAColumnAndDropsItOnClose checks that a second read
// of a group gets the column the first one read, and that closing the
// reader frees its columns.
func TestColumnCacheSharesAColumnAndDropsItOnClose(t *testing.T) {
	r := openReader(t, scanRows(20), "status")
	before := segment.ColumnCacheUsed()

	a, err := r.ReadGroup(0, []string{"n"})
	if err != nil {
		t.Fatal(err)
	}

	b, err := r.ReadCells(0, []string{"n"}, func(k int) bool { return k == 3 })
	if err != nil {
		t.Fatal(err)
	}

	if a.Cells[0] != b.Cells[0] || segment.ColumnCacheUsed() <= before {
		t.Fatalf("the second read did not share the cached column (%d bytes before, %d after)", before, segment.ColumnCacheUsed())
	}

	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	if used := segment.ColumnCacheUsed(); used != before {
		t.Fatalf("after close the cache holds %d bytes, want %d", used, before)
	}
}

func TestReadGroupCellsAndRest(t *testing.T) {
	r := openReader(t, scanRows(20), "status")

	g, err := r.ReadGroup(0, []string{"n", "tag", "tags", "missing"})
	if err != nil {
		t.Fatal(err)
	}

	if g.IDs[3] != "r3" || g.Seqs[3] != 4 {
		t.Fatalf("id/seq of row 3 = %s/%d", g.IDs[3], g.Seqs[3])
	}

	n := g.Cells[0].At(3)

	if !n.Known || n.List || n.Vals[0].Num != 3 {
		t.Fatalf("n[3] = %+v", n)
	}

	tag := g.Cells[1].At(5)

	if !tag.Known || tag.Vals[0].Kind != segment.ScalarString || tag.Vals[0].Str != "five" {
		t.Fatalf("tag[5] from _rest = %+v", tag)
	}

	tags := g.Cells[2].At(2)

	if !tags.Known || !tags.List || len(tags.Vals) != 2 || tags.Vals[1].Str != "r2" {
		t.Fatalf("tags[2] = %+v", tags)
	}

	if g.Cells[2].At(1).Known {
		t.Fatal("tags[1] is absent: it must be undecided")
	}

	if g.Cells[3].At(0).Known {
		t.Fatal("a path that is not a column must be undecided")
	}
}
