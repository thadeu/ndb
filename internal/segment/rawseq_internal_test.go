package segment

import (
	"io"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
)

// countReader counts the reads of a segment file.
type countReader struct {
	io.ReaderAt
	reads atomic.Int64
}

func (c *countReader) ReadAt(p []byte, off int64) (int, error) {
	c.reads.Add(1)

	return c.ReaderAt.ReadAt(p, off)
}

func countedReader(t testing.TB, rows []Row) (*parquetReader, *countReader) {
	data, _, err := NewWriter().Encode(rows, nil)
	if err != nil {
		t.Fatal(err)
	}

	cr := &countReader{ReaderAt: strings.NewReader(string(data))}

	r, err := decode(cr, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { r.Close() })

	return r, cr
}

// A compaction reads every document of a segment in row order. RawSeq reads
// the _raw column one row group at a time with a large buffer: far fewer
// reads of the file than a Raw of each row, which reads page by page.
func TestRawSeqReadsTheRowsInOrderWithFewReads(t *testing.T) {
	withPageBytes(t, 4<<10)

	rows := docsOf(5000)

	r, cr := countedReader(t, rows)
	cr.reads.Store(0)

	for i := range rows {
		got, err := r.Raw(i)
		if err != nil || string(got) != string(rows[i].Raw) {
			t.Fatalf("raw %d: %.40s %v", i, got, err)
		}
	}

	byPage := cr.reads.Load()

	r, cr = countedReader(t, rows)
	cr.reads.Store(0)

	raw := r.RawSeq()

	for i := range rows {
		got, err := raw(i)
		if err != nil || string(got) != string(rows[i].Raw) {
			t.Fatalf("seq %d: %.40s %v", i, got, err)
		}
	}

	seq := cr.reads.Load()

	if seq*5 > byPage {
		t.Fatalf("RawSeq made %d reads, Raw made %d: want at most a fifth", seq, byPage)
	}
}

// Rows asked out of order (a compaction in cluster_by order) are still
// right: RawSeq falls back to the page of the row.
func TestRawSeqOutOfOrderIsRight(t *testing.T) {
	withPageBytes(t, 4<<10)

	rows := docsOf(5000)
	r, _ := countedReader(t, rows)
	raw := r.RawSeq()

	for _, i := range rand.New(rand.NewPCG(3, 4)).Perm(len(rows)) {
		got, err := raw(i)
		if err != nil || string(got) != string(rows[i].Raw) {
			t.Fatalf("row %d: %.40s %v", i, got, err)
		}
	}

	if _, err := raw(len(rows)); err == nil {
		t.Fatal("a row out of range: want an error")
	}
}
