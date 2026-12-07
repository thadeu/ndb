package collection_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
)

// A top n over more groups than the group table holds runs in hash passes:
// each pass keeps the groups of its share of the keys, and the answer is
// the top n of all of them. A pipeline that answers every group still gets
// group_limit_exceeded.
func TestATopNOverTheGroupLimitRunsInPasses(t *testing.T) {
	cols := make([]collection.Named, 3)

	for i := range cols {
		name := fmt.Sprintf("calls-%d", i)
		c := openData(t, t.TempDir(), catalog.Def{Name: name})
		t.Cleanup(func() { c.Close() })

		sealBatch(t, c, rangeDocs(0, 3000, func(k int) string {
			return fmt.Sprintf(`{"_id":"c%04d","caller":"n%04d","secs":%d}`, k, k, k%97+i)
		}))

		c.SetGroupLimit(400 << 10)

		cols[i] = collection.Named{Name: name, C: c}
	}

	top := `{"explain":true,"pipeline":[{"$group":{"_id":"$caller","secs":{"$sum":"$secs"},"n":{"$count":{}}}},{"$sort":{"secs":-1,"_id":1}},{"$limit":3}]}`
	want := `{"_id":"n0096","n":3,"secs":291} {"_id":"n0193","n":3,"secs":291} {"_id":"n0290","n":3,"secs":291}`

	rows := func(page collection.Page) string {
		var out []string

		for _, r := range page.Rows {
			out = append(out, string(r))
		}

		return strings.Join(out, " ")
	}

	p, err := cols[0].C.ParseAggregate([]byte(top))
	if err != nil {
		t.Fatal(err)
	}

	page, err := cols[0].C.Aggregate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}

	if want1 := `{"_id":"n0096","n":1,"secs":96} {"_id":"n0193","n":1,"secs":96} {"_id":"n0290","n":1,"secs":96}`; rows(page) != want1 {
		t.Fatalf("one collection: %s, want %s", rows(page), want1)
	}

	if page.Explain.Passes < 2 {
		t.Fatalf("one collection ran in %d passes, want 2 or more", page.Explain.Passes)
	}

	page, err = collection.AggregateMany(ctx, cols, []byte(top))
	if err != nil {
		t.Fatal(err)
	}

	if rows(page) != want || page.Explain.Passes < 2 || page.Explain.Collections != 3 {
		ex, _ := json.Marshal(page.Explain)
		t.Fatalf("pattern: %s %s, want %s in 2 or more passes", rows(page), ex, want)
	}

	all := `{"pipeline":[{"$group":{"_id":"$caller","secs":{"$sum":"$secs"}}}],"limit":10}`

	if _, err := collection.AggregateMany(ctx, cols, []byte(all)); err == nil || !strings.Contains(err.Error(), "group_limit_exceeded") {
		t.Fatalf("every group: err %v, want group_limit_exceeded", err)
	}
}
