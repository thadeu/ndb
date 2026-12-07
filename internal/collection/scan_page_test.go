package collection_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

// TestPageWithNoSortStopsReading checks that a page with no sort and no
// count stops reading a segment once it holds its rows, and that skip, a
// cursor and a count still answer like a full read.
func TestPageWithNoSortStopsReading(t *testing.T) {
	c := openData(t, t.TempDir(), catalog.Def{})
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	docs := rangeDocs(0, 3000, func(i int) string {
		return fmt.Sprintf(`{"_id":"d%05d","kind":"k%d","n":%d}`, i, i%3, i)
	})

	sealBatch(t, c, docs)
	bulk(t, ref, docs)
	waitReady(t, c)

	for _, tc := range []struct {
		body  string
		reads int
	}{
		{`{"query":{"kind":"k1"},"limit":5}`, 1},
		{`{"query":{"kind":"k1"},"limit":5,"skip":400}`, 2},
		{`{"query":{"kind":"k1"},"limit":5,"count":true}`, 3},
		{`{"query":{"kind":"k1"},"limit":5,"skip":990}`, 3},
	} {
		if got, want := answersOf(t, c, tc.body), answersOf(t, ref, tc.body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", tc.body, got, want)
		}

		if e := explainOf(t, c, tc.body); e.RowGroupsRead != tc.reads {
			t.Fatalf("%s: read %d row groups, want %d", tc.body, e.RowGroupsRead, tc.reads)
		}
	}
}
