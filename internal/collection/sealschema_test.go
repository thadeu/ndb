package collection_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/collection"
	"github.com/thadeu/ndb/internal/query"
)

// A seal writes its segment with the columns of the last one. Documents of
// the same shape, then a new field, a value of another kind and a missing
// field: every document is found by each of its fields, from the segments.
func TestSealWithTheColumnsOfTheLastSegmentKeepsEveryField(t *testing.T) {
	c := openSealed(t, t.TempDir(), collection.Config{SealAge: time.Hour})

	put := func(docs ...string) {
		t.Helper()

		for _, d := range docs {
			if _, err := c.Insert(context.Background(), doc(d)); err != nil {
				t.Fatal(err)
			}
		}

		mustSeal(t, c)
	}

	count := func(body string) int {
		t.Helper()

		q, err := query.Parse([]byte(body), query.Options{})
		if err != nil {
			t.Fatal(err)
		}

		page, err := c.Query(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}

		return len(page.Rows)
	}

	for batch := range 3 {
		var docs []string

		for i := range 20 {
			docs = append(docs, fmt.Sprintf(`{"_id":"a%d-%02d","status":"s%d","n":%d,"who":{"name":"n%d"}}`, batch, i, i%2, i, i%5))
		}

		put(docs...)
	}

	put(`{"_id":"new-field","status":"s0","n":1,"who":{"name":"n1"},"extra":"x1"}`, `{"_id":"same-shape","status":"s1","n":2,"who":{"name":"n2"}}`)
	put(`{"_id":"other-kind","status":"s0","n":"three","who":{"name":"n3"}}`)
	put(`{"_id":"no-field","status":"s1","who":{"name":"n4"}}`, `{"_id":"extra-again","status":"s1","n":7,"who":{"name":"n4"},"extra":"x1"}`)

	if c.Segments() != 6 {
		t.Fatalf("segments = %d, want 6", c.Segments())
	}

	for body, want := range map[string]int{
		`{"query":{"extra":"x1"}}`:                  2,
		`{"query":{"n":"three"}}`:                   1,
		`{"query":{"n":7}}`:                         4,
		`{"query":{"n":{"$exists":false}}}`:         1,
		`{"query":{"who.name":"n4"}}`:               14,
		`{"query":{"status":"s0"}}`:                 32,
		`{"query":{"extra":{"$exists":true}}}`:      2,
		`{"query":{"status":"s1","who.name":"n2"}}`: 7,
	} {
		if got := count(body); got != want {
			t.Errorf("%s: %d rows, want %d", body, got, want)
		}
	}
}
