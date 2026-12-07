package collection_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/thadeu/ndb/internal/agg"
	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
)

// The rows of an $unwind pipeline must be the ones a script gets when it
// expands the arrays by hand: in the memtable and in segments.
func TestUnwindGivesTheRowsOfAHandExpansion(t *testing.T) {
	r := rand.New(rand.NewPCG(26, 2))
	root := t.TempDir()

	c := openData(t, root, catalog.Def{Name: "orders", Indexes: []string{"status"}})

	defer c.Close()

	type item struct {
		Sku string `json:"sku"`
		Qty int    `json:"qty"`
	}

	type order struct {
		ID     string `json:"_id"`
		Status string `json:"status"`
		Items  any    `json:"items,omitempty"`
	}

	var orders []order

	write := func(from, to int) {
		docs := make([][]byte, 0, to-from)

		for i := from; i < to; i++ {
			o := order{ID: fmt.Sprintf("o%04d", i), Status: []string{"paid", "open"}[r.IntN(2)]}

			switch r.IntN(8) {
			case 0:
			case 1:
				o.Items = []item{}
			case 2:
				o.Items = item{Sku: "solo", Qty: 1 + r.IntN(5)}
			default:
				items := make([]item, 1+r.IntN(4))

				for k := range items {
					items[k] = item{Sku: fmt.Sprintf("s%d", r.IntN(6)), Qty: 1 + r.IntN(9)}
				}

				o.Items = items
			}

			raw, _ := json.Marshal(o)

			docs = append(docs, raw)
			orders = append(orders, o)
		}

		if _, err := c.Insert(ctx, docs...); err != nil {
			t.Fatal(err)
		}
	}

	// want is the answer by hand: quantity, lines and orders per sku, for
	// the paid orders and the items with qty >= minQty.
	want := func(minQty int) []string {
		type sum struct {
			qty, lines int
			orders     map[string]bool
		}

		by := map[string]*sum{}

		for _, o := range orders {
			if o.Status != "paid" {
				continue
			}

			var items []item

			switch v := o.Items.(type) {
			case []item:
				items = v
			case item:
				items = []item{v}
			}

			for _, it := range items {
				if it.Qty < minQty {
					continue
				}

				if by[it.Sku] == nil {
					by[it.Sku] = &sum{orders: map[string]bool{}}
				}

				by[it.Sku].qty += it.Qty
				by[it.Sku].lines++
				by[it.Sku].orders[o.ID] = true
			}
		}

		var out []string

		for sku, s := range by {
			out = append(out, fmt.Sprintf("%s qty=%d lines=%d orders=%d", sku, s.qty, s.lines, len(s.orders)))
		}

		slices.Sort(out)

		return out
	}

	got := func(minQty int) []string {
		body := fmt.Sprintf(`{"pipeline":[
			{"$match":{"status":"paid"}},
			{"$unwind":"$items"},
			{"$match":{"items.qty":{"$gte":%d}}},
			{"$group":{"_id":"$items.sku","qty":{"$sum":"$items.qty"},"lines":{"$count":{}},"orders":{"$distinct":"$_id"}}}],"limit":1000}`, minQty)

		p, err := c.ParseAggregate([]byte(body))
		if err != nil {
			t.Fatal(err)
		}

		page, err := c.Aggregate(ctx, p)
		if err != nil {
			t.Fatal(err)
		}

		var out []string

		for _, row := range page.Rows {
			var m map[string]any

			if err := json.Unmarshal(row, &m); err != nil {
				t.Fatal(err)
			}

			out = append(out, fmt.Sprintf("%v qty=%v lines=%v orders=%v", m["_id"], m["qty"], m["lines"], m["orders"]))
		}

		slices.Sort(out)

		return out
	}

	check := func(stage string) {
		for _, minQty := range []int{0, 3, 7, 99} {
			if g, w := got(minQty), want(minQty); !slices.Equal(g, w) {
				t.Fatalf("%s, qty >= %d:\n got %s\nwant %s", stage, minQty, strings.Join(g, "; "), strings.Join(w, "; "))
			}
		}
	}

	write(0, 800)
	waitReady(t, c)
	check("memtable")

	if err := c.Seal(); err != nil {
		t.Fatal(err)
	}

	check("sealed")

	write(800, 1200)
	check("sealed and memtable")
}

// An $unwind of an array of scalars reads the array from its column: the
// rows are those of a hand expansion, in the memtable and in segments, and
// a segment whose arrays are all scalars fetches no document.
func TestUnwindReadsAnArrayOfScalarsFromItsColumn(t *testing.T) {
	r := rand.New(rand.NewPCG(7, 11))
	pool := []string{"vip", "anual", "urgente", "retido"}

	type note struct {
		ID     string `json:"_id"`
		Status string `json:"status"`
		Amount int    `json:"amount"`
		Tags   any    `json:"tags,omitempty"`
	}

	gen := func(i int, clean bool) note {
		n := note{ID: fmt.Sprintf("n%05d", i), Status: []string{"issued", "failed"}[r.IntN(2)], Amount: 1 + r.IntN(100)}
		tags := make([]string, 1+r.IntN(3))

		for k := range tags {
			tags[k] = pool[r.IntN(len(pool))]
		}

		n.Tags = tags

		if clean {
			return n
		}

		switch r.IntN(6) {
		case 0:
			n.Tags = nil
		case 1:
			n.Tags = []string{}
		case 2:
			n.Tags = "solo"
		case 3:
			n.Tags = []any{"vip", map[string]any{"x": 1}}
		}

		return n
	}

	want := func(notes []note) []string {
		type sum struct{ n, amount int }

		by := map[string]*sum{}

		for _, n := range notes {
			var tags []any

			switch v := n.Tags.(type) {
			case []string:
				for _, s := range v {
					tags = append(tags, s)
				}
			case []any:
				tags = v
			case string:
				tags = []any{v}
			}

			for _, tag := range tags {
				key := fmt.Sprint(tag)

				if _, ok := tag.(map[string]any); ok {
					key = "map[x:1]"
				}

				if by[key] == nil {
					by[key] = &sum{}
				}

				by[key].n++
				by[key].amount += n.Amount
			}
		}

		var out []string

		for k, s := range by {
			out = append(out, fmt.Sprintf("%s n=%d amount=%d", k, s.n, s.amount))
		}

		slices.Sort(out)

		return out
	}

	run := func(c interface {
		ParseAggregate([]byte) (*agg.Pipeline, error)
		Aggregate(context.Context, *agg.Pipeline) (collection.Page, error)
	},
	) ([]string, *collection.Explain) {
		p, err := c.ParseAggregate([]byte(`{"explain":true,"limit":100,"pipeline":[{"$unwind":"$tags"},{"$group":{"_id":"$tags","n":{"$count":{}},"amount":{"$sum":"$amount"}}}]}`))
		if err != nil {
			t.Fatal(err)
		}

		page, err := c.Aggregate(ctx, p)
		if err != nil {
			t.Fatal(err)
		}

		var out []string

		for _, row := range page.Rows {
			var m map[string]any

			if err := json.Unmarshal(row, &m); err != nil {
				t.Fatal(err)
			}

			out = append(out, fmt.Sprintf("%v n=%v amount=%v", m["_id"], m["n"], m["amount"]))
		}

		slices.Sort(out)

		return out, page.Explain
	}

	for _, clean := range []bool{true, false} {
		c := openData(t, t.TempDir(), catalog.Def{Name: "notes"})

		var notes []note

		insert := func(from, to int) {
			docs := make([][]byte, 0, to-from)

			for i := from; i < to; i++ {
				n := gen(i, clean)
				raw, _ := json.Marshal(n)

				docs = append(docs, raw)
				notes = append(notes, n)
			}

			if _, err := c.Insert(ctx, docs...); err != nil {
				t.Fatal(err)
			}
		}

		check := func(stage string) *collection.Explain {
			got, ex := run(c)

			if w := want(notes); !slices.Equal(got, w) {
				t.Fatalf("clean %v, %s:\n got %s\nwant %s", clean, stage, strings.Join(got, "; "), strings.Join(w, "; "))
			}

			return ex
		}

		insert(0, 3000)
		waitReady(t, c)
		check("memtable")

		if err := c.Seal(); err != nil {
			t.Fatal(err)
		}

		ex := check("sealed")

		if clean && ex.RawFetched != 0 {
			t.Fatalf("an array of scalars fetched %d documents, want 0", ex.RawFetched)
		}

		insert(3000, 3500)
		check("sealed and memtable")

		c.Close()
	}
}
