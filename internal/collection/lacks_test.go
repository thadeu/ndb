package collection_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

// A filter on a field that no document has (a typo: "customer. email")
// read and decoded every document of every segment to find that none
// matches: 2 million documents for an empty answer. A segment now tells
// that none of its documents has the field, and a condition that needs the
// field skips it with no read. A condition that a missing field satisfies
// still reads, and a field that documents have with no column (a value too
// large) is still found.
func TestAFilterOnAFieldThatNoDocumentHasReadsNoDocument(t *testing.T) {
	const segs, per = 4, 500

	c := openData(t, t.TempDir(), catalog.Def{})
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	large := strings.Repeat("y", 5<<10)

	for seg := range segs {
		docs := rangeDocs(seg*per, (seg+1)*per, func(i int) string {
			extra := ""

			if seg == 2 {
				extra = fmt.Sprintf(`,"late":"v%d"`, i%7)
			}

			if i == 3 {
				extra += `,"body":"needle ` + large + `"`
			}

			return fmt.Sprintf(`{"_id":"d%05d","status":"s%d","customer":{"email":"u%d@vieira.com"},"n":%d%s}`, i, i%3, i, i, extra)
		})

		sealBatch(t, c, docs)
		bulk(t, ref, docs)
	}

	same := func(body string) {
		t.Helper()

		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %d rows %q\nwant %d rows %q", body, len(got), first(got), len(want), first(want))
		}
	}

	// No document has the field: nothing is read.
	for _, body := range []string{
		`{"query":{"customer. email":{"$regex":"vieira"}},"limit":100,"count":true}`,
		`{"query":{"nope":"x"},"limit":100,"count":true}`,
		`{"query":{"status":"s1","customer.phone":{"$gt":"1"}},"sort":{"n":-1},"limit":10,"count":true}`,
	} {
		same(body)

		e := explainOf(t, c, body)

		if e.RowsRead != 0 || e.RawFetched != 0 || e.RowGroupsRead != 0 {
			t.Fatalf("%s: %+v, want no row read", body, *e)
		}
	}

	// One segment has the field: only that one is read.
	late := `{"query":{"late":"v3"},"limit":500,"count":true}`

	same(late)

	if e := explainOf(t, c, late); e.RowsRead > per || e.RowsMatched == 0 {
		t.Fatalf("%s: %+v, want the rows of one segment read", late, *e)
	}

	// A missing field satisfies these: they answer as before.
	for _, body := range []string{
		`{"query":{"nope":null},"limit":5,"count":true}`,
		`{"query":{"nope":{"$ne":"x"}},"limit":5,"count":true}`,
		`{"query":{"nope":{"$exists":false}},"limit":5,"count":true}`,
		`{"query":{"$or":[{"nope":"x"},{"status":"s1"}]},"limit":5,"count":true}`,
		`{"query":{"late":{"$exists":false},"status":"s2"},"limit":5,"count":true}`,
		`{"query":{"nope":{}},"limit":5,"count":true}`,
	} {
		same(body)
	}

	// A field with no column, in a document: still found.
	same(`{"query":{"body":{"$regex":"^needle"}},"limit":5,"count":true}`)

	if got := answersOf(t, c, `{"query":{"body":{"$regex":"^needle"}},"fields":["_id"],"limit":5}`); len(got) != 1 {
		t.Fatalf("the document with the large body: %q", got)
	}

	// The same in an aggregate.
	agg := `{"pipeline":[{"$match":{"customer. email":{"$regex":"vieira"}}},{"$group":{"_id":"$status","n":{"$count":{}}}}],"explain":true}`

	p, err := c.ParseAggregate([]byte(agg))
	if err != nil {
		t.Fatal(err)
	}

	page, err := c.Aggregate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}

	if len(page.Rows) != 0 || page.Explain == nil || page.Explain.RowsRead != 0 {
		t.Fatalf("aggregate: %d rows, %+v, want no row read", len(page.Rows), page.Explain)
	}
}

func first(rows []string) string {
	if len(rows) == 0 {
		return ""
	}

	return rows[0][:min(len(rows[0]), 120)]
}
