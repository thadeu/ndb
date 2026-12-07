package collection_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

// TestScanMemoAnswersLikeTheMemtable runs queries and aggregations on
// columns of few values, over several row groups, where the scan converts
// and matches each distinct value once: the answers are the same as from
// the memtable, which reads each document.
func TestScanMemoAnswersLikeTheMemtable(t *testing.T) {
	c := openData(t, t.TempDir(), catalog.Def{})
	ref := openData(t, t.TempDir(), catalog.Def{})

	t.Cleanup(func() {
		c.Close()
		ref.Close()
	})

	docs := rangeDocs(0, 3000, func(i int) string {
		return fmt.Sprintf(`{"_id":"d%05d","status":"s%d","city":"c%d","n":%d,"at":"2026-01-01T%02d:00:00Z","name":"name %d"}`,
			i, i%4, i%9, i%13, i%24, i%500)
	})

	sealBatch(t, c, docs)
	bulk(t, ref, docs)
	waitReady(t, c)

	for _, body := range []string{
		`{"query":{"status":"s1"},"limit":20,"count":true}`,
		`{"query":{"city":{"$regex":"^c[1-3]$"}},"limit":20,"count":true}`,
		`{"query":{"name":{"$regex":"9$"}},"limit":30,"count":true}`,
		`{"query":{"status":"s2","city":"c3"},"sort":{"n":-1},"limit":10,"count":true}`,
		`{"query":{"at":{"$gte":"2026-01-01T20:00:00Z"}},"sort":{"at":1},"limit":5,"count":true}`,
		`{"query":{"status":{"$in":["s1","s3"]}},"sort":{"city":1},"limit":15}`,
		`{"query":{"_id":{"$gte":"d02990"}},"limit":5}`,
	} {
		if got, want := answersOf(t, c, body), answersOf(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}
	}

	for _, body := range []string{
		`{"pipeline":[{"$match":{"status":"s1"}},{"$group":{"_id":"$city","c":{"$count":{}},"t":{"$sum":"$n"}}},{"$sort":{"_id":1}}]}`,
		`{"pipeline":[{"$group":{"_id":{"s":"$status","n":"$n"},"c":{"$count":{}}}},{"$sort":{"_id":1}}]}`,
		`{"pipeline":[{"$match":{"city":"c2"}},{"$group":{"_id":"$at","c":{"$count":{}}}},{"$sort":{"_id":1}}]}`,
	} {
		if got, want := aggRows(t, c, body), aggRows(t, ref, body); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", body, got, want)
		}
	}
}
