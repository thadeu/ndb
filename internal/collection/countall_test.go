package collection_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
)

// The count of a sorted page is a read of its own. It kept one row, so
// each unit of each segment read its first row group to find it before it
// counted the other groups from their live bits: with no filter, a sorted
// page over 10 million documents read 450 000 of them (1.4 s) for a total
// that the segments already know. The count now keeps no row: a row group
// whose live rows all match is counted and not read.
func TestACountWithNoFilterReadsNoDocument(t *testing.T) {
	const segs, per = 8, 1500

	c := openData(t, t.TempDir(), catalog.Def{Indexes: []string{"n"}})
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	for seg := range segs {
		docs := rangeDocs(seg*per, (seg+1)*per, func(i int) string {
			return fmt.Sprintf(`{"_id":"d%05d","city":"c%d","n":%d}`, i, i%3, (i*7919)%(segs*per))
		})

		sealBatch(t, c, docs)
		bulk(t, ref, docs)
	}

	// Rows in the memtable and a deleted row are in the total too.
	fresh := rangeDocs(segs*per, segs*per+40, func(i int) string {
		return fmt.Sprintf(`{"_id":"d%05d","city":"c%d","n":%d}`, i, i%3, i)
	})

	for _, col := range []*collection.Collection{c, ref} {
		if n, err := col.Delete(context.Background(), []byte(`{"_id":"d00007"}`), false); err != nil || n != 1 {
			t.Fatalf("delete: %d, %v", n, err)
		}
	}

	bulk(t, c, fresh)
	bulk(t, ref, fresh)
	waitReady(t, c)

	const total = segs*per + 40 - 1

	for body, most := range map[string]int{
		`{"limit":500,"count":true}`:                       segs * per,
		`{"sort":{"n":-1},"limit":100,"count":true}`:       segs*101 + 100,
		`{"sort":{"n":1},"limit":200,"count":true}`:        segs*201 + 100,
		`{"query":{},"sort":{"n":1},"limit":90,"count":7}`: segs*101 + 100,
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}

		p := rq(t, c, body)

		if p.Total == nil || (*p.Total != total && !p.TotalGTE) {
			t.Fatalf("%s: total = %v, want %d", body, p.Total, total)
		}

		if p.Examined > most {
			t.Fatalf("%s: examined %d rows, want at most %d: the count reads no row group", body, p.Examined, most)
		}

		if got, want := walkPages(t, c, body), walkPages(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s walk: got %d rows, want %d rows", body, len(got), len(want))
		}
	}

	// A count with a filter that no index answers still reads the rows.
	body := `{"query":{"city":"c1"},"limit":10,"count":true}`

	if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
		t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
	}
}
