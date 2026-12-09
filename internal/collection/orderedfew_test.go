package collection_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

// A sorted page whose filter an index answers with a few rows walked the
// whole key file of the sort field to find them: 54 notes of one customer,
// sorted by issued_at, took the time of a walk over 2 million keys. When
// the index of the filter gives fewer rows than the ordered read may read,
// the page reads those rows and sorts them, with no walk.
func TestASortedPageOfAFewIndexedRowsDoesNotWalkTheSortIndex(t *testing.T) {
	const segs, per = 6, 2000

	c := openData(t, t.TempDir(), catalog.Def{Indexes: []string{"customer", "n", "city,n"}})
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	for seg := range segs {
		docs := rangeDocs(seg*per, (seg+1)*per, func(i int) string {
			return fmt.Sprintf(`{"_id":"d%05d","customer":"k%d","city":"c%d","n":%d}`, i, i%400, i%3, (i*7919)%(segs*per))
		})

		sealBatch(t, c, docs)
		bulk(t, ref, docs)
	}

	waitReady(t, c)

	// 30 rows of one customer: the index of the filter gives them.
	for _, body := range []string{
		`{"query":{"customer":"k7"},"sort":{"n":-1},"limit":100}`,
		`{"query":{"customer":"k7"},"sort":{"n":1},"limit":10,"count":true}`,
		`{"query":{"customer":"k7","n":{"$gte":100}},"sort":{"n":-1},"limit":100}`,
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		e := explainOf(t, c, body)

		if e.Plan != "index:customer" || e.Ordered != "" || e.RowsRead > 30 {
			t.Fatalf("%s: %+v, want the 30 rows of the index of the filter, with no ordered read", body, *e)
		}

		if got, want := walkPages(t, c, body), walkPages(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s walk: got %d rows, want %d rows", body, len(got), len(want))
		}
	}

	// Many rows match: the page is still read in the order of the index.
	for body, ordered := range map[string]string{
		`{"sort":{"n":-1},"limit":20}`:                       "n",
		`{"query":{"city":"c1"},"sort":{"n":-1},"limit":20}`: "city,n",
	} {
		if e := explainOf(t, c, body); e.Ordered != ordered {
			t.Fatalf("%s: %+v, want the read in the order of %s", body, *e, ordered)
		}
	}
}
