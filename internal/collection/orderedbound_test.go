package collection_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

// A sorted page read in index order took the rows of the page from each
// segment: with 8 segments, a page of 100 read 800 documents and kept 100.
// The key files tell, before any document is read, the key of the last row
// of the page over all the segments; each segment then reads up to that
// key, so the page reads about its own rows. A filter that the index does
// not bind can leave the page short: the read then goes on as before.
func TestOrderedReadReadsThePageOverAllSegmentsNotPerSegment(t *testing.T) {
	const segs, per = 8, 1500

	def := catalog.Def{Indexes: []string{"city,n"}}
	c := openData(t, t.TempDir(), def)
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	for seg := range segs {
		docs := rangeDocs(seg*per, (seg+1)*per, func(i int) string {
			return fmt.Sprintf(`{"_id":"d%05d","city":"c%d","n":%d,"odd":%t}`, i, i%3, (i*7919)%(segs*per), i%2 == 1)
		})

		sealBatch(t, c, docs)
		bulk(t, ref, docs)
	}

	waitReady(t, c)

	for _, body := range []string{
		`{"query":{"city":"c1"},"sort":{"n":-1},"limit":100}`,
		`{"query":{"city":"c1"},"sort":{"n":1},"limit":100}`,
		`{"query":{"city":"c2"},"sort":{"n":-1},"limit":40,"skip":25}`,
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		e := explainOf(t, c, body)

		if e.Ordered != "city,n" || e.RawFetched > 101+segs {
			t.Fatalf("%s: %+v, want about 101 documents read, not 101 for each of the %d segments", body, *e, segs)
		}

		if got, want := walkPages(t, c, body), walkPages(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s walk: got %d rows, want %d rows", body, len(got), len(want))
		}
	}

	// Half the rows fail a condition that the index does not bind: the page
	// is short at the key of its last row, and the read goes on.
	for _, body := range []string{
		`{"query":{"city":"c1","odd":true},"sort":{"n":-1},"limit":100}`,
		`{"query":{"city":"c0","odd":false},"sort":{"n":1},"limit":30}`,
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		if got, want := walkPages(t, c, body), walkPages(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s walk: got %d rows, want %d rows", body, len(got), len(want))
		}
	}
}
