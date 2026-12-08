package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestClusterByKeepsTheRowsOfOneKeyTogether declares cluster_by on a
// partitioned collection that already holds documents: the compaction puts
// the rows of each tenant together, so a tenant reads one row group, and the
// reads give the same rows in the same order as before.
func TestClusterByKeepsTheRowsOfOneKeyTogether(t *testing.T) {
	_, h := newHandler(t)

	expectStatus(t, call(h, "PUT", "/notes", `{"time":"ts","partition_by":"month","indexes":["tenant"]}`), http.StatusOK)

	docs := make([]string, 0, 4096)

	for i := range 4096 {
		docs = append(docs, fmt.Sprintf(`{"_id":"n%04d","ts":"2025-01-%02dT12:00:00Z","tenant":"t%02d","n":%d}`, i, 1+i%28, i%8, i))
	}

	expectStatus(t, call(h, "POST", "/notes/_bulk", `{"docs":[`+strings.Join(docs, ",")+`]}`), http.StatusOK)
	expectStatus(t, call(h, "POST", "/notes-2025-01/_compact?wait=true", ``), http.StatusOK)

	tenant := `{"query":{"tenant":"t03"},"count":true,"explain":true,"limit":10000}`

	if got := explainOf(t, h, "/notes/_search", tenant)["row_groups_read"]; got != float64(4) {
		t.Fatalf("before cluster_by, a tenant read %v row groups, want 4", got)
	}

	expectStatus(t, call(h, "PUT", "/notes", `{"cluster_by":"tenant"}`), http.StatusOK)

	def := call(h, "GET", "/notes-2025-01", ``).Body.String()

	if !strings.Contains(def, `"cluster_by":"tenant"`) {
		t.Fatalf("the partition definition has no cluster_by: %s", def)
	}

	expectStatus(t, call(h, "POST", "/notes-2025-01/_compact?wait=true", ``), http.StatusOK)

	if got := explainOf(t, h, "/notes/_search", tenant)["row_groups_read"]; got != float64(1) {
		t.Fatalf("after cluster_by, a tenant read %v row groups, want 1", got)
	}

	ids := func(body string) string {
		rec := call(h, "POST", "/notes/_search", body)

		expectStatus(t, rec, http.StatusOK)

		var out []string

		for line := range strings.Lines(rec.Body.String()) {
			var doc struct {
				ID string `json:"_id"`
			}

			if err := json.Unmarshal([]byte(line), &doc); err != nil {
				t.Fatalf("%q: %v", line, err)
			}

			out = append(out, doc.ID)
		}

		return strings.Join(out, ",")
	}

	for _, tc := range []struct{ body, want string }{
		{`{"limit":4}`, "n0000,n0001,n0002,n0003"},
		{`{"query":{"tenant":"t05"},"limit":3}`, "n0005,n0013,n0021"},
		{`{"query":{"tenant":{"$in":["t03","t01"]}},"limit":3}`, "n0001,n0003,n0009"},
		{`{"query":{"n":{"$gte":4090}},"limit":3}`, "n4090,n4091,n4092"},
		{`{"sort":{"n":-1},"limit":2}`, "n4095,n4094"},
	} {
		if got := ids(tc.body); got != tc.want {
			t.Fatalf("%s: got %s, want %s", tc.body, got, tc.want)
		}
	}

	if got := explainOf(t, h, "/notes/_search", `{"limit":4,"explain":true}`)["row_groups_read"]; got.(float64) > 3 {
		t.Fatalf("a page with no sort read %v row groups of 4: a group whose rows all come after the page is skipped", got)
	}

	if got := strings.TrimSpace(call(h, "POST", "/notes/_count", `{"query":{"tenant":"t05"}}`).Body.String()); got != `{"count":512}` {
		t.Fatalf("count of t05 = %s", got)
	}
}
