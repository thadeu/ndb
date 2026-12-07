package collection_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
	"github.com/thadeu/ndb/internal/prio"
	"github.com/thadeu/ndb/internal/query"
)

// answerIn runs a search or an aggregate with ctx and gives its rows and
// total.
func answerIn(ctx context.Context, c *collection.Collection, body string, isAgg bool) ([]string, error) {
	var (
		p   collection.Page
		err error
	)

	if isAgg {
		pl, perr := c.ParseAggregate([]byte(body))
		if perr != nil {
			return nil, perr
		}

		p, err = c.Aggregate(ctx, pl)
	} else {
		q, perr := query.Parse([]byte(body), query.Options{})
		if perr != nil {
			return nil, perr
		}

		p, err = c.Query(ctx, q)
	}

	if err != nil {
		return nil, err
	}

	out := make([]string, 0, len(p.Rows)+1)

	for _, r := range p.Rows {
		out = append(out, string(r))
	}

	if p.Total != nil {
		out = append(out, fmt.Sprintf("total=%d", *p.Total))
	}

	return out, nil
}

// TestQueriesOfManyUsersKeepTheirOwnRows runs the queries of many tenants
// at once, demoted and paused at each row group, over the shared column
// cache, and checks that each gets the answer it gets alone.
func TestQueriesOfManyUsersKeepTheirOwnRows(t *testing.T) {
	oldBudget, oldPause := prio.Budget, prio.MaxPause
	prio.Budget, prio.MaxPause = 1024, time.Millisecond

	t.Cleanup(func() { prio.Budget, prio.MaxPause = oldBudget, oldPause })

	c := openData(t, t.TempDir(), catalog.Def{})
	t.Cleanup(func() { c.Close() })

	statuses := []string{"issued", "failed", "canceled", "draft"}

	for part := range 3 {
		sealBatch(t, c, rangeDocs(part*8000, (part+1)*8000, func(i int) string {
			return fmt.Sprintf(`{"_id":"d%06d","tenant":"t%d","status":%q,"flag":%t,"n":%d,"name":"cliente %d"}`, i, i%8, statuses[i/8%4], i%5 == 0, i, i%300)
		}))
	}

	waitReady(t, c)

	type job struct {
		body  string
		isAgg bool
	}

	var jobs []job

	for tn := range 8 {
		jobs = append(jobs,
			job{fmt.Sprintf(`{"query":{"tenant":"t%d","status":"failed"},"sort":{"n":-1},"limit":20,"count":true}`, tn), false},
			job{fmt.Sprintf(`{"query":{"tenant":"t%d","flag":true},"limit":15}`, tn), false},
			job{fmt.Sprintf(`{"query":{"tenant":"t%d","name":{"$regex":"cliente 1"}},"limit":30,"count":true}`, tn), false},
			job{fmt.Sprintf(`{"pipeline":[{"$match":{"tenant":"t%d"}},{"$group":{"_id":"$status","c":{"$count":{}},"s":{"$sum":"$n"}}},{"$sort":{"_id":1}}]}`, tn), true},
		)
	}

	want := make([][]string, len(jobs))

	for i, j := range jobs {
		got, err := answerIn(context.Background(), c, j.body, j.isAgg)
		if err != nil {
			t.Fatalf("%s: %v", j.body, err)
		}

		if len(got) == 0 {
			t.Fatalf("%s: no rows, the test checks nothing", j.body)
		}

		want[i] = got
	}

	var wg sync.WaitGroup

	errs := make(chan string, 64)

	for u := range 32 {
		wg.Add(1)

		go func(u int) {
			defer wg.Done()

			r := rand.New(rand.NewPCG(uint64(u), 3))

			for range 25 {
				i := r.IntN(len(jobs))
				ctx, end := prio.Start(context.Background(), nil)
				got, err := answerIn(ctx, c, jobs[i].body, jobs[i].isAgg)

				end()

				if err != nil || !slices.Equal(got, want[i]) {
					select {
					case errs <- fmt.Sprintf("%s: err %v\n got %q\nwant %q", jobs[i].body, err, got, want[i]):
					default:
					}
				}
			}
		}(u)
	}

	wg.Wait()
	close(errs)

	for e := range errs {
		t.Error(e)
	}

	if prio.Foreground() != 0 {
		t.Fatalf("foreground %d after every query ended", prio.Foreground())
	}
}
