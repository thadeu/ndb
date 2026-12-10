package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The cost of fields seen by a client (.plans/backlog/fields-projection.md):
// a read of one large document by _id over the unix socket, with the
// answer read to the end. A client asks for fields to read less, so a read
// with fields must not cost more than the read of the whole document.

const fieldsDocID = "t1:inbound:default"

// fieldsDoc is one config document of about size bytes: 40 small keys of
// the tenant, then the large arrays (menus about 70% of the bytes, agents
// and agent_groups the rest).
func fieldsDoc(size int) map[string]any {
	tenant := map[string]any{"status": "active"}

	for k := range 40 {
		tenant[fmt.Sprintf("key_%02d", k)] = fmt.Sprintf("value of key %d", k)
	}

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

	return map[string]any{"_id": fieldsDocID, "version": "2026-12-10T17:02:25.000Z", "deleted": false, "tenant": tenant}
}

func fieldsServer(tb testing.TB, size int) *http.Client {
	tb.Helper()

	client := unixServer(tb)
	body, _ := json.Marshal(map[string]any{"docs": []any{fieldsDoc(size)}})

	resp, err := client.Post("http://ndb/configs/_bulk", "application/json", bytes.NewReader(body))
	if err != nil {
		tb.Fatal(err)
	}

	resp.Body.Close()

	return client
}

// fieldsSearch is the body of a search of the document with fields (nil:
// the whole document).
func fieldsSearch(fields []string) []byte {
	body := map[string]any{"query": map[string]any{"_id": fieldsDocID}, "limit": 1}

	if fields != nil {
		body["fields"] = fields
	}

	raw, _ := json.Marshal(body)

	return raw
}

// fieldsRead sends one search and reads the answer; it gives its size.
func fieldsRead(tb testing.TB, client *http.Client, body []byte) int64 {
	resp, err := client.Post("http://ndb/configs/_search", "application/json", bytes.NewReader(body))
	if err != nil {
		tb.Fatal(err)
	}

	n, _ := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		tb.Fatalf("status %d", resp.StatusCode)
	}

	return n
}

var (
	fieldsTwo     = []string{"version", "deleted"}
	fieldsMost    = []string{"version", "deleted", "tenant.status", "tenant.menus"}
	fieldsExclude = []string{"-tenant.agents", "-tenant.agent_groups"}
)

func init() {
	for k := range 40 {
		fieldsMost = append(fieldsMost, fmt.Sprintf("tenant.key_%02d", k))
	}
}

func benchFieldsHTTP(b *testing.B, fields []string) {
	client := fieldsServer(b, 200_000)
	body := fieldsSearch(fields)

	b.ReportAllocs()
	b.ResetTimer()

	for range b.N {
		b.SetBytes(fieldsRead(b, client, body))
	}
}

func BenchmarkFieldsHTTPWhole(b *testing.B)   { benchFieldsHTTP(b, nil) }
func BenchmarkFieldsHTTPTwo(b *testing.B)     { benchFieldsHTTP(b, fieldsTwo) }
func BenchmarkFieldsHTTPMost(b *testing.B)    { benchFieldsHTTP(b, fieldsMost) }
func BenchmarkFieldsHTTPExclude(b *testing.B) { benchFieldsHTTP(b, fieldsExclude) }

// TestFieldsCostLessThanWhole: on a 200 KB document, a read of 2 fields
// costs less than the read of the whole document, and a read of most of
// it (by inclusion or by exclusion) costs at most 1.5x.
func TestFieldsCostLessThanWhole(t *testing.T) {
	if testing.Short() {
		t.Skip("a timing comparison: not in -short")
	}

	client := fieldsServer(t, 200_000)

	run := func(fields []string) float64 {
		body := fieldsSearch(fields)

		r := testing.Benchmark(func(b *testing.B) {
			for range b.N {
				fieldsRead(b, client, body)
			}
		})

		return float64(r.NsPerOp())
	}

	whole := run(nil)
	two := run(fieldsTwo)
	most := run(fieldsMost)
	exclude := run(fieldsExclude)

	t.Logf("200 KB: whole %.0f ns, 2 fields %.0f ns (%.2fx), most %.0f ns (%.2fx), exclusion %.0f ns (%.2fx)",
		whole, two, two/whole, most, most/whole, exclude, exclude/whole)

	if two >= whole {
		t.Errorf("2 fields cost %.2fx the whole document, want less than 1x", two/whole)
	}

	if most > whole*1.5 {
		t.Errorf("most fields cost %.2fx the whole document, want at most 1.5x", most/whole)
	}

	if exclude > whole*1.5 {
		t.Errorf("exclusion costs %.2fx the whole document, want at most 1.5x", exclude/whole)
	}
}
