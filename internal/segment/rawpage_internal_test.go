package segment

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"
)

func docsOf(n int) []Row {
	rows := make([]Row, n)

	for i := range rows {
		id := fmt.Sprintf("id-%06d", i)
		doc := fmt.Sprintf(`{"_id":%q,"n":%d,"text":%q}`, id, i, strings.Repeat("abcdefgh", 30+i%7))
		rows[i] = Row{ID: id, V: 1, Seq: uint64(i + 1), Tx: uint64(i + 1), Raw: []byte(doc)}
	}

	return rows
}

func withPageBytes(t testing.TB, n int) {
	old := PageBufferBytes
	PageBufferBytes = n

	t.Cleanup(func() { PageBufferBytes = old })
}

func encodeRows(t testing.TB, rows []Row) *parquetReader {
	data, _, err := NewWriter().Encode(rows, nil)
	if err != nil {
		t.Fatal(err)
	}

	r, err := decode(strings.NewReader(string(data)), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { r.Close() })

	return r
}

func TestRawReadsEveryRowFromSmallPages(t *testing.T) {
	withPageBytes(t, 4<<10)

	rows := docsOf(3000)
	r := encodeRows(t, rows)

	if pages := len(r.pageStarts(0)); pages < 10 {
		t.Fatalf("group 0 has %d pages, want many small pages", pages)
	}

	order := rand.New(rand.NewPCG(1, 2)).Perm(len(rows))

	for _, i := range order {
		got, err := r.Raw(i)
		if err != nil {
			t.Fatal(err)
		}

		if string(got) != string(rows[i].Raw) {
			t.Fatalf("row %d: got %.60s, want %.60s", i, got, rows[i].Raw)
		}
	}
}

func TestRawDecodesOnlyThePageOfTheRow(t *testing.T) {
	withPageBytes(t, 4<<10)

	r := encodeRows(t, docsOf(1024))
	before := groups.cachedBytes()

	if _, err := r.Raw(700); err != nil {
		t.Fatal(err)
	}

	added := groups.cachedBytes() - before

	if added <= 0 || added > 16<<10 {
		t.Fatalf("one get cached %d bytes, want one page of about 4 KiB", added)
	}
}

func TestRawWithOnePagePerGroup(t *testing.T) {
	rows := docsOf(50)
	r := encodeRows(t, rows)

	for i := range rows {
		got, err := r.Raw(i)
		if err != nil {
			t.Fatal(err)
		}

		if string(got) != string(rows[i].Raw) {
			t.Fatalf("row %d differs", i)
		}
	}
}

func TestClosedReaderLeavesNoPagesInCache(t *testing.T) {
	withPageBytes(t, 4<<10)

	r := encodeRows(t, docsOf(2048))

	for i := 0; i < 2048; i += 100 {
		if _, err := r.Raw(i); err != nil {
			t.Fatal(err)
		}
	}

	r.Close()

	groups.mu.Lock()
	defer groups.mu.Unlock()

	for k := range groups.items {
		if k.r == r {
			t.Fatal("a page of a closed reader is still in the cache")
		}
	}
}

// BenchmarkRawPages measures the page size of the _raw column on real
// documents: NDB_BENCH_NDJSON is a file with one document per line (the
// ndb-poc dump of fake NFS-e notes). It reports the segment size, a random
// get with a cold cache, and a read of every row in order.
func BenchmarkRawPages(b *testing.B) {
	path := os.Getenv("NDB_BENCH_NDJSON")
	if path == "" {
		b.Skip("set NDB_BENCH_NDJSON")
	}

	rows := ndjsonRows(b, path)

	for _, size := range []int{16 << 10, 32 << 10, 64 << 10, 256 << 10} {
		b.Run(fmt.Sprintf("page=%dKiB", size>>10), func(b *testing.B) {
			withPageBytes(b, size)

			data, _, err := NewWriter().Encode(rows, nil)
			if err != nil {
				b.Fatal(err)
			}

			r, err := decode(strings.NewReader(string(data)), int64(len(data)))
			if err != nil {
				b.Fatal(err)
			}

			defer r.Close()

			rnd := rand.New(rand.NewPCG(3, 4))

			b.ResetTimer()

			for range b.N {
				groups.drop(r)

				if _, err := r.Raw(rnd.IntN(len(rows))); err != nil {
					b.Fatal(err)
				}
			}

			b.StopTimer()

			groups.drop(r)

			start := time.Now()

			for i := range rows {
				if _, err := r.Raw(i); err != nil {
					b.Fatal(err)
				}
			}

			b.ReportMetric(float64(len(data))/float64(len(rows)), "bytes/doc")
			b.ReportMetric(float64(time.Since(start).Microseconds())/1000, "ms-all-rows")
		})
	}
}

func ndjsonRows(b *testing.B, path string) []Row {
	f, err := os.Open(path)
	if err != nil {
		b.Fatal(err)
	}

	defer f.Close()

	var rows []Row

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)

	for sc.Scan() {
		var head struct {
			ID string `json:"ID"`
		}

		_ = json.Unmarshal(sc.Bytes(), &head)

		rows = append(rows, Row{ID: head.ID, V: 1, Seq: uint64(len(rows) + 1), Raw: append([]byte(nil), sc.Bytes()...)})
	}

	return rows
}
