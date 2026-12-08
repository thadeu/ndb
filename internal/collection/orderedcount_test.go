package collection_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

// A sorted page with a count read every match to count it, so it lost the
// read in index order: a page of 100 rows of 12 000 read 12 000 documents.
// An answer envelope counts by default, so every sorted page of a console
// paid that. The page is now read in index order, and the count is a read
// of its own that fetches no document: the total is the same, and the page
// reads about its own rows.
func TestASortedPageWithACountIsStillReadInIndexOrder(t *testing.T) {
	const segs, per = 8, 1500

	c := openData(t, t.TempDir(), catalog.Def{Indexes: []string{"n", "city,n"}})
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

	for body, ordered := range map[string]string{
		`{"sort":{"n":-1},"limit":100,"count":true}`:                                "n",
		`{"query":{},"sort":{"n":1},"limit":50,"skip":10,"count":true}`:             "n",
		`{"query":{"city":"c1"},"sort":{"n":-1},"limit":100,"count":true}`:          "city,n",
		`{"query":{"city":"c1"},"sort":{"n":-1},"limit":100,"count":1000}`:          "city,n",
		`{"query":{"city":"c2","odd":true},"sort":{"n":1},"limit":20,"count":true}`: "city,n",
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		p := rq(t, c, body)

		if p.Total == nil {
			t.Fatalf("%s: no total", body)
		}

		e := explainOf(t, c, body)

		if e.Ordered != ordered || e.RawFetched > 1000 {
			t.Fatalf("%s: %+v, want the read in the order of %s and the rows of the page read, not the %d rows", body, *e, ordered, segs*per)
		}

		if got, want := walkPages(t, c, body), walkPages(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s walk: got %d rows, want %d rows", body, len(got), len(want))
		}
	}
}
