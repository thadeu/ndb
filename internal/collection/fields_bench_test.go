package collection_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
	"github.com/thadeu/ndb/internal/fs"
	"github.com/thadeu/ndb/internal/query"
)

// The cost of fields on one large document (.plans/backlog/fields-projection.md),
// in the collection alone. The check that fields cost less than the whole
// document is TestFieldsCostLessThanWhole in internal/server: here the
// whole document costs nothing (the stored bytes, not sent anywhere).

const fieldsDocID = "t1:inbound:default"

// fieldsDoc is one config document of about size bytes: 40 small keys of
// the tenant, then the large arrays (menus about 70% of the bytes, agents
// and agent_groups the rest).
func fieldsDoc(size int) []byte {
	tenant := map[string]any{}

	for k := range 40 {
		tenant[fmt.Sprintf("key_%02d", k)] = fmt.Sprintf("value of key %d", k)
	}

	tenant["status"] = "active"

	var menus, agents, groups []any

	for len(menus)*400 < size*7/10 {
		n := len(menus)
		menus = append(menus, map[string]any{"app_id": n, "number": n % 10, "name": "Menu " + strings.Repeat("x", 300), "agents": []any{map[string]any{"agent_id": n}}})
	}

	for len(agents)*400 < size*2/10 {
		n := len(agents)
		agents = append(agents, map[string]any{"app_id": n, "name": "Agent " + strings.Repeat("y", 300), "extension": 200 + n, "user": nil})
	}

	for len(groups)*400 < size/10 {
		n := len(groups)
		groups = append(groups, map[string]any{"app_id": n, "name": "Group " + strings.Repeat("z", 300), "agent_ids": []int{n, n + 1}})
	}

	tenant["menus"] = menus
	tenant["agents"] = agents
	tenant["agent_groups"] = groups

	doc, err := json.Marshal(map[string]any{"_id": fieldsDocID, "version": "2026-12-10T17:02:25.000Z", "deleted": false, "tenant": tenant})
	if err != nil {
		panic(err)
	}

	return doc
}

func fieldsCollection(tb testing.TB, size int) *collection.Collection {
	tb.Helper()

	def := catalog.Def{Name: "configs", Durability: catalog.Relaxed}

	c, err := collection.Open(collection.Config{Dir: tb.TempDir(), FS: fs.OS{}, Def: def})
	if err != nil {
		tb.Fatal(err)
	}

	tb.Cleanup(func() { c.Close() })

	if _, err := c.Insert(ctx, fieldsDoc(size)); err != nil {
		tb.Fatal(err)
	}

	return c
}

// fieldsRead is one read of the document by _id with the fields (none: the
// whole document).
func fieldsRead(tb testing.TB, c *collection.Collection, fields []string) {
	body := map[string]any{"query": map[string]any{"_id": fieldsDocID}, "limit": 1}

	if fields != nil {
		body["fields"] = fields
	}

	raw, _ := json.Marshal(body)

	q, err := query.Parse(raw, query.Options{})
	if err != nil {
		tb.Fatal(err)
	}

	p, err := c.Query(ctx, q)

	if err != nil || len(p.Rows) != 1 {
		tb.Fatal(err, len(p.Rows))
	}
}

var (
	fieldsTwo  = []string{"version", "deleted"}
	fieldsMost = []string{"version", "deleted", "tenant.status", "tenant.menus"}
)

func init() {
	for k := range 40 {
		fieldsMost = append(fieldsMost, fmt.Sprintf("tenant.key_%02d", k))
	}
}

func benchFields(b *testing.B, size int, fields []string) {
	c := fieldsCollection(b, size)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		fieldsRead(b, c, fields)
	}
}

func benchFieldsGet(b *testing.B, size int) {
	c := fieldsCollection(b, size)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		if _, ok := c.Get(fieldsDocID); !ok {
			b.Fatal("not found")
		}
	}
}

func BenchmarkFields200KGet(b *testing.B)   { benchFieldsGet(b, 200_000) }
func BenchmarkFields200KWhole(b *testing.B) { benchFields(b, 200_000, nil) }
func BenchmarkFields200KTwo(b *testing.B)   { benchFields(b, 200_000, fieldsTwo) }
func BenchmarkFields200KMost(b *testing.B)  { benchFields(b, 200_000, fieldsMost) }
func BenchmarkFields60KWhole(b *testing.B)  { benchFields(b, 60_000, nil) }
func BenchmarkFields60KMost(b *testing.B)   { benchFields(b, 60_000, fieldsMost) }
