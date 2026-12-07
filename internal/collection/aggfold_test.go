package collection_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
)

// TestPatternAggregateMergesEachTableWhenItEnds checks that the group
// tables of a pattern read merge as each collection ends: 8 collections
// with the same 1000 groups fit a budget of about two tables, where 8
// tables alive at once would not.
func TestPatternAggregateMergesEachTableWhenItEnds(t *testing.T) {
	old := collection.SetPatternWorkers(1)

	t.Cleanup(func() { collection.SetPatternWorkers(old) })

	var cols []collection.Named

	for i := range 8 {
		c := openData(t, t.TempDir(), catalog.Def{Name: fmt.Sprintf("logs-%d", i)})
		t.Cleanup(func() { c.Close() })

		sealBatch(t, c, rangeDocs(0, 1000, func(k int) string {
			return fmt.Sprintf(`{"_id":"d%04d","k":"k%04d","n":%d}`, k, k, i)
		}))

		c.SetGroupLimit(900 << 10)

		cols = append(cols, collection.Named{Name: fmt.Sprintf("logs-%d", i), C: c})
	}

	page, err := collection.AggregateMany(ctx, cols, []byte(`{"pipeline":[{"$group":{"_id":"$k","n":{"$count":{}},"s":{"$sum":"$n"}}},{"$sort":{"_id":1}}],"limit":5000}`))
	if err != nil {
		t.Fatal(err)
	}

	if len(page.Rows) != 1000 {
		t.Fatalf("%d groups, want 1000", len(page.Rows))
	}

	if want := `{"_id":"k0000","n":8,"s":28}`; string(page.Rows[0]) != want {
		t.Fatalf("first group %s, want %s", page.Rows[0], want)
	}

	_ = slices.Clone(page.Rows)
}
