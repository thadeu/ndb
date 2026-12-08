package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// A count with a number counts up to it: the read stops once the page is
// full and the count is over the number, and the answer says the total is
// at least that (X-Ndb-Total-Relation: gte). count: true still counts every
// match (eq).
func TestACountWithANumberStopsOverIt(t *testing.T) {
	_, h := newHandler(t)

	docs := make([]string, 0, 4096)

	for i := range 4096 {
		docs = append(docs, fmt.Sprintf(`{"_id":"n%04d","tenant":"t%02d","n":%d}`, i, i%8, i))
	}

	expectStatus(t, call(h, "POST", "/notes/_bulk", `{"docs":[`+strings.Join(docs, ",")+`]}`), http.StatusOK)
	expectStatus(t, call(h, "POST", "/notes/_compact?wait=true", ``), http.StatusOK)

	search := func(body string) (total, relation string, ex map[string]any) {
		t.Helper()

		rec := call(h, "POST", "/notes/_search", body)
		expectStatus(t, rec, http.StatusOK)

		json.Unmarshal([]byte(rec.Header().Get("X-Ndb-Explain")), &ex)

		return rec.Header().Get("X-Ndb-Total"), rec.Header().Get("X-Ndb-Total-Relation"), ex
	}

	total, rel, ex := search(`{"query":{"tenant":"t03"},"count":100,"limit":10,"explain":true}`)

	if total != "100" || rel != "gte" || ex["row_groups_read"] != float64(1) {
		t.Fatalf("count 100: total %s %s, %v row groups read; want 100 gte and 1 row group", total, rel, ex["row_groups_read"])
	}

	total, rel, ex = search(`{"query":{"tenant":"t03"},"count":true,"limit":10,"explain":true}`)

	if total != "512" || rel != "eq" || ex["row_groups_read"] != float64(4) {
		t.Fatalf("count true: total %s %s, %v row groups read; want 512 eq and 4", total, rel, ex["row_groups_read"])
	}

	if total, rel, _ = search(`{"query":{"tenant":"t03"},"count":1000,"limit":10}`); total != "512" || rel != "eq" {
		t.Fatalf("count 1000: total %s %s, want 512 eq", total, rel)
	}

	for _, body := range []string{`{"count":0}`, `{"count":-5}`, `{"count":"x"}`, `{"count":1.5}`} {
		rec := call(h, "POST", "/notes/_search", body)
		expectStatus(t, rec, http.StatusBadRequest)

		if code := errorCode(t, rec); code != "invalid_query" {
			t.Fatalf("%s: %s, want invalid_query", body, code)
		}
	}
}

// Over the partitions, a capped count stops reading partitions like a page
// with no count: newest first with a sort by time, in name order with no
// sort.
func TestACountWithANumberStopsOverThePartitions(t *testing.T) {
	_, h := newHandler(t)

	expectStatus(t, call(h, "PUT", "/ev", `{"time":"ts","partition_by":"month"}`), http.StatusOK)

	docs := make([]string, 0, 600)

	for m := 1; m <= 12; m++ {
		for d := range 50 {
			docs = append(docs, fmt.Sprintf(`{"_id":"e%02d%02d","ts":"2025-%02d-%02dT10:00:00Z","n":%d}`, m, d, m, 1+d%28, d))
		}
	}

	expectStatus(t, call(h, "POST", "/ev/_bulk", `{"docs":[`+strings.Join(docs, ",")+`]}`), http.StatusOK)

	for _, body := range []string{
		`{"sort":{"ts":-1},"limit":5,"count":60,"explain":true}`,
		`{"limit":5,"count":60,"explain":true}`,
	} {
		rec := call(h, "POST", "/ev/_search", body)
		expectStatus(t, rec, http.StatusOK)

		var ex map[string]any

		json.Unmarshal([]byte(rec.Header().Get("X-Ndb-Explain")), &ex)

		if rec.Header().Get("X-Ndb-Total") != "60" || rec.Header().Get("X-Ndb-Total-Relation") != "gte" || ex["collections"] != float64(2) {
			t.Fatalf("%s: total %s %s, %v collections read; want 60 gte and 2", body, rec.Header().Get("X-Ndb-Total"), rec.Header().Get("X-Ndb-Total-Relation"), ex["collections"])
		}
	}

	rec := call(h, "POST", "/ev/_search", `{"sort":{"ts":-1},"limit":5,"count":true,"explain":true}`)
	expectStatus(t, rec, http.StatusOK)

	if rec.Header().Get("X-Ndb-Total") != "600" || rec.Header().Get("X-Ndb-Total-Relation") != "eq" {
		t.Fatalf("count true: total %s %s, want 600 eq", rec.Header().Get("X-Ndb-Total"), rec.Header().Get("X-Ndb-Total-Relation"))
	}
}
