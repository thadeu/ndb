package collection_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

// Two compound indexes can give the order of a sorted page: "city,n" and
// "tenant,n" for city = x, tenant = y, sort n. The read took the first by
// name. With a city of a third of the rows and a tenant of 1 in 20, the
// order of "city,n" reads about 20 documents to keep one; the order of
// "tenant,n" reads about 3. The read now takes the index whose bound
// values have the fewest rows.
func TestOrderedReadTakesTheCompoundIndexWithTheFewestRows(t *testing.T) {
	const segs, per = 6, 2000

	c := openData(t, t.TempDir(), catalog.Def{Indexes: []string{"city,n", "tenant,n"}})
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	for seg := range segs {
		docs := rangeDocs(seg*per, (seg+1)*per, func(i int) string {
			return fmt.Sprintf(`{"_id":"d%05d","city":"c%d","tenant":"t%d","n":%d}`, i, i%3, i%20, (i*7919)%(segs*per))
		})

		sealBatch(t, c, docs)
		bulk(t, ref, docs)
	}

	waitReady(t, c)

	for _, body := range []string{
		`{"query":{"city":"c1","tenant":"t4"},"sort":{"n":-1},"limit":50}`,
		`{"query":{"tenant":"t4","city":"c1"},"sort":{"n":1},"limit":50,"count":true}`,
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		e := explainOf(t, c, body)

		// A third of the rows of the tenant are of the city: the page is
		// short at the key of its 51st row, and the read goes on to a later
		// key, not to the end of every segment.
		if e.Ordered != "tenant,n" || e.RawFetched > 300 {
			t.Fatalf("%s: %+v, want the order of tenant,n (600 rows), not of city,n (4000 rows), and about 200 documents read", body, *e)
		}

		if got, want := walkPages(t, c, body), walkPages(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s walk: got %d rows, want %d rows", body, len(got), len(want))
		}
	}

	// One index only binds its first field: it gives the order.
	if e := explainOf(t, c, `{"query":{"city":"c2"},"sort":{"n":-1},"limit":20}`); e.Ordered != "city,n" {
		t.Fatalf("city alone: %+v, want the order of city,n", *e)
	}
}
