package collection_test

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
)

// orderedDoc is a document for the ordered reads: a tenant (sometimes
// missing, null or an array), a time (sometimes missing or null) and a
// number of mixed types, so the index order meets every edge.
func orderedDoc(r *rand.Rand, i int) string {
	fields := []string{fmt.Sprintf(`"_id":"d%05d"`, i)}

	switch r.IntN(12) {
	case 0:
	case 1:
		fields = append(fields, `"tenant":null`)
	case 2:
		fields = append(fields, fmt.Sprintf(`"tenant":["t%d","t%d"]`, r.IntN(4), r.IntN(4)))
	default:
		fields = append(fields, fmt.Sprintf(`"tenant":"t%d"`, r.IntN(4)))
	}

	switch r.IntN(10) {
	case 0:
	case 1:
		fields = append(fields, `"at":null`)
	default:
		fields = append(fields, fmt.Sprintf(`"at":"2026-0%d-%02dT%02d:00:00Z"`, 1+r.IntN(3), 1+r.IntN(28), r.IntN(24)))
	}

	switch r.IntN(8) {
	case 0:
	case 1:
		fields = append(fields, fmt.Sprintf(`"n":"s%d"`, r.IntN(5)))
	case 2:
		fields = append(fields, fmt.Sprintf(`"n":[%d,%d]`, r.IntN(50), r.IntN(50)))
	default:
		fields = append(fields, fmt.Sprintf(`"n":%d`, r.IntN(50)))
	}

	return "{" + strings.Join(fields, ",") + "}"
}

var orderedQueries = []string{
	`{"query":{"tenant":"t1"},"sort":{"at":-1},"limit":5}`,
	`{"query":{"tenant":"t1"},"sort":{"at":1},"limit":5}`,
	`{"query":{"tenant":"t2","n":{"$gte":10}},"sort":{"at":-1},"limit":7}`,
	`{"query":{"tenant":"t3"},"sort":{"at":-1,"n":1},"limit":4,"skip":3}`,
	`{"query":{"tenant":"t0","at":{"$gte":"2026-02-01T00:00:00Z"}},"sort":{"at":1},"limit":6}`,
	`{"query":{"tenant":"t0","at":{"$lt":"2026-02-15T00:00:00Z"}},"sort":{"at":-1},"limit":6}`,
	`{"sort":{"at":-1},"limit":9}`,
	`{"sort":{"at":1},"limit":9}`,
	`{"query":{"tenant":"t1"},"sort":{"n":-1},"limit":8}`,
	`{"sort":{"n":1},"limit":8}`,
	`{"query":{"n":{"$gt":20}},"sort":{"n":1},"limit":8}`,
	`{"sort":{"_id":1},"limit":11}`,
	`{"sort":{"_id":-1},"limit":11}`,
	`{"query":{"tenant":"t2"},"sort":{"_id":1},"limit":10}`,
	`{"query":{"tenant":"t2"},"sort":{"_id":-1},"limit":10,"fields":["_id","at"]}`,
	`{"query":{"tenant":"t9"},"sort":{"at":-1},"limit":3}`,
	`{"query":{"n":{"$lt":20}},"sort":{"n":-1},"limit":8}`,
	`{"query":{"n":{"$gte":5,"$lt":30}},"sort":{"n":1},"limit":6}`,
	`{"query":{"tenant":"t1","at":{"$gte":"2026-02-01T00:00:00Z","$lt":"2026-03-01T00:00:00Z"}},"sort":{"at":-1},"limit":5}`,
	`{"query":{"tenant":{"$in":["t1","t2"]}},"sort":{"at":-1},"limit":5}`,
	`{"sort":{"at":-1},"limit":9,"skip":4}`,
	`{"query":{"tenant":null},"sort":{"at":1},"limit":5}`,
}

// TestOrderedReadsAnswerLikeAScan runs sorted pages, and every page of a
// cursor walk, on a collection held in memory and on one in segments with
// the indexes that let a page read in index order. Updates and deletes
// leave old versions in older segments.
func TestOrderedReadsAnswerLikeAScan(t *testing.T) {
	for _, seed := range []uint64{41, 42, 43, 44} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { orderedAgainstScan(t, seed) })
	}
}

func orderedAgainstScan(t *testing.T, seed uint64) {
	r := rand.New(rand.NewPCG(seed, 7))
	root := t.TempDir()
	def := catalog.Def{Time: "at"}
	ref := openData(t, filepath.Join(root, "ref"), def)

	def.Indexes = []string{"tenant", "at", "n", "tenant,at"}
	sealed := openData(t, filepath.Join(root, "sealed"), def)

	t.Cleanup(func() {
		ref.Close()
		sealed.Close()
	})

	both := func(fn func(c *collection.Collection)) {
		fn(ref)
		fn(sealed)
	}

	id := 0

	for batch := range 6 {
		docs := make([]string, 0, 280)

		for range 280 {
			docs = append(docs, orderedDoc(r, id))
			id++
		}

		both(func(c *collection.Collection) { bulk(t, c, docs) })

		for range 20 {
			doc := orderedDoc(r, r.IntN(id))

			both(func(c *collection.Collection) {
				if _, err := c.Upsert(ctx, 0, []byte(doc)); err != nil {
					t.Fatal(err)
				}
			})
		}

		for range 5 {
			body := fmt.Sprintf(`{"query":{"_id":"d%05d"}}`, r.IntN(id))

			both(func(c *collection.Collection) {
				if _, err := c.Delete(ctx, []byte(body), false); err != nil {
					t.Fatal(err)
				}
			})
		}

		if batch < 5 {
			if err := sealed.Seal(); err != nil {
				t.Fatal(err)
			}
		}
	}

	waitReady(t, sealed)

	ordered := 0

	for _, body := range orderedQueries {
		if explainOf(t, sealed, body).Ordered != "" {
			ordered++
		}

		if got, want := answersOf(t, sealed, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		if got, want := walkPages(t, sealed, body), walkPages(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s walk:\n got %d rows\nwant %d rows", body, len(got), len(want))
		}
	}

	// A page whose filter an index answers with a few rows is not read in
	// key order (source.atMost): it reads those rows and sorts them.
	if ordered < len(orderedQueries)-5 {
		t.Fatalf("%d of %d queries read in key order", ordered, len(orderedQueries))
	}
}

// TestOrderedReadOnASparseIndexScans checks that a sort on a field that
// few documents have does not read every other document one by one.
func TestOrderedReadOnASparseIndexScans(t *testing.T) {
	c := openData(t, t.TempDir(), catalog.Def{Indexes: []string{"rare"}})
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	docs := rangeDocs(0, 3000, func(i int) string {
		if i%50 == 0 {
			return fmt.Sprintf(`{"_id":"d%05d","rare":%d}`, i, i%7)
		}

		return fmt.Sprintf(`{"_id":"d%05d","n":%d}`, i, i)
	})

	sealBatch(t, c, docs)
	bulk(t, ref, docs)
	waitReady(t, c)

	for _, body := range []string{
		`{"sort":{"rare":-1},"limit":5}`,
		`{"sort":{"rare":1},"limit":5}`,
		`{"query":{"n":{"$gt":10}},"sort":{"rare":1},"limit":5}`,
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		if e := explainOf(t, c, body); e.RowGroupsRead != 3 {
			t.Fatalf("%s: %+v, want the column scan of the segment", body, *e)
		}
	}
}

// TestOrderedReadReadsOnlyThePage checks that a sorted page with a compound
// index reads about the rows of the page in each segment, not every
// match, and that the next page of a cursor costs the same.
func TestOrderedReadReadsOnlyThePage(t *testing.T) {
	c := openData(t, t.TempDir(), catalog.Def{Time: "at", Indexes: []string{"tenant,at"}})

	t.Cleanup(func() { c.Close() })

	for seg := range 4 {
		sealBatch(t, c, rangeDocs(seg*2000, (seg+1)*2000, func(i int) string {
			return fmt.Sprintf(`{"_id":"d%05d","tenant":"t%d","at":"2026-01-01T00:00:00Z","n":%d}`, i, i%5, i)
		}))
	}

	waitReady(t, c)

	body := `{"query":{"tenant":"t1"},"sort":{"n":-1},"limit":10}`

	if e := explainOf(t, c, body); e.RowsRead < 1600 {
		t.Fatalf("sort on a field out of the index: read %d rows, want every match", e.RowsRead)
	}

	c2 := openData(t, t.TempDir(), catalog.Def{Time: "at", Indexes: []string{"tenant,n"}})

	t.Cleanup(func() { c2.Close() })

	for seg := range 4 {
		sealBatch(t, c2, rangeDocs(seg*2000, (seg+1)*2000, func(i int) string {
			return fmt.Sprintf(`{"_id":"d%05d","tenant":"t%d","n":%d}`, i, i%5, i)
		}))
	}

	waitReady(t, c2)

	e := explainOf(t, c2, body)

	if e.Ordered != "tenant,n" || e.RowsRead > 4*11 {
		t.Fatalf("ordered page: %+v, want at most %d rows read in index order", e, 4*11)
	}

	first := rq(t, c2, body)
	next := explainOf(t, c2, fmt.Sprintf(`{"after":%q,%s`, first.Next, body[1:]))

	if next.RowsRead > 4*12 {
		t.Fatalf("next page read %d rows", next.RowsRead)
	}
}
