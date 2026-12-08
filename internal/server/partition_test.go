package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/engine"
)

func seedCalls(t *testing.T) http.Handler {
	t.Helper()

	_, h := newHandler(t)

	rec := call(h, "PUT", "/calls", `{"time":"ts","indexes":["status"],"partition_by":"month"}`)

	expectStatus(t, rec, http.StatusOK)

	docs := `[
		{"_id":"a","ts":"2026-09-10T10:00:00Z","status":"answered","n":1},
		{"_id":"b","ts":"2026-10-10T10:00:00Z","status":"missed","n":2},
		{"_id":"c","ts":"2026-10-20T10:00:00Z","status":"answered","n":3},
		{"_id":"d","ts":"2026-11-01T10:00:00Z","status":"missed","n":4}
	]`

	expectStatus(t, call(h, "POST", "/calls/_bulk", `{"docs":`+docs+`}`), http.StatusOK)

	return h
}

func TestPartitionRouting(t *testing.T) {
	h := seedCalls(t)

	rec := call(h, "GET", "/calls", "")

	expectStatus(t, rec, http.StatusOK)

	if !strings.Contains(rec.Body.String(), `"partitions":["calls-2026-09","calls-2026-10","calls-2026-11"]`) {
		t.Fatalf("get = %s", rec.Body.String())
	}

	rows := rowsOf(t, call(h, "POST", "/calls/_search", `{"query":{"status":"answered"},"sort":{"ts":1}}`).Body.String())

	if got := ids(rows); !slices.Equal(got, []string{"a", "c"}) || rows[1].Coll != "calls-2026-10" {
		t.Fatalf("search = %+v", rows)
	}

	if got := strings.TrimSpace(call(h, "POST", "/calls/_count", `{"query":{"status":"missed"}}`).Body.String()); got != `{"count":2}` {
		t.Fatalf("count = %s", got)
	}

	agg := call(h, "POST", "/calls/_aggregate", `{"pipeline":[{"$group":{"_id":"$status","n":{"$sum":"$n"}}}]}`).Body.String()

	if strings.Fields(agg)[0] != `{"_id":"answered","n":4}` {
		t.Fatalf("aggregate = %s", agg)
	}

	// The partition of one document, by its time field.
	expectStatus(t, call(h, "POST", "/calls/_doc", `{"_id":"e","ts":"2026-12-24T10:00:00Z","status":"answered"}`), http.StatusOK)
	expectStatus(t, call(h, "GET", "/calls-2026-12/_doc/e", ""), http.StatusOK)

	// A document without the time field.
	expectStatus(t, call(h, "POST", "/calls/_doc", `{"_id":"x"}`), http.StatusBadRequest)
}

func TestPartitionByID(t *testing.T) {
	h := seedCalls(t)

	if doc := decodeMap(t, call(h, "GET", "/calls/_doc/b", "").Body.String()); doc["n"] != float64(2) {
		t.Fatalf("get b = %v", doc)
	}

	rec := call(h, "POST", "/calls/_update/b", `{"update":{"$inc":{"n":10}}}`)

	if got := decodeMap(t, rec.Body.String()); got["matched"] != float64(1) {
		t.Fatalf("update b = %s", rec.Body.String())
	}

	expectStatus(t, call(h, "GET", "/calls/_doc/nope", ""), http.StatusNotFound)

	if got := strings.TrimSpace(call(h, "POST", "/calls/_update/nope", `{"update":{"$set":{"x":1}}}`).Body.String()); got != `{"matched":0,"modified":0}` {
		t.Fatalf("update missing = %s", got)
	}

	// Upsert by id creates the document in the partition of its time.
	call(h, "POST", "/calls/_update/z", `{"update":{"$set":{"ts":"2026-08-05T00:00:00Z","status":"new"}},"upsert":true}`)
	expectStatus(t, call(h, "GET", "/calls-2026-08/_doc/z", ""), http.StatusOK)

	if got := strings.TrimSpace(call(h, "DELETE", "/calls/_doc/a", "").Body.String()); got != `{"deleted":1}` {
		t.Fatalf("delete a = %s", got)
	}

	// Upsert in _bulk merges in the partition of the time field.
	rec = call(h, "POST", "/calls/_bulk", `{"docs":[{"_id":"c","ts":"2026-10-20T10:00:00Z","status":"done"}],"upsert":true}`)

	if !strings.Contains(rec.Body.String(), `"_v":2`) {
		t.Fatalf("bulk upsert = %s", rec.Body.String())
	}
}

func TestPartitionByQueryAndAdmin(t *testing.T) {
	h := seedCalls(t)

	rec := call(h, "POST", "/calls/_update_by_query", `{"query":{"status":"missed"},"update":{"$set":{"seen":true}},"many":true}`)

	if got := decodeMap(t, rec.Body.String()); got["matched"] != float64(2) {
		t.Fatalf("update many = %s", rec.Body.String())
	}

	rec = call(h, "POST", "/calls/_delete_by_query", `{"query":{"status":"answered"},"many":true}`)

	if got := strings.TrimSpace(rec.Body.String()); got != `{"deleted":2}` {
		t.Fatalf("delete many = %s", got)
	}

	expectStatus(t, call(h, "PUT", "/calls/_indexes/n", ""), http.StatusOK)

	if !strings.Contains(call(h, "GET", "/calls-2026-09", "").Body.String(), `"n"`) {
		t.Fatal("the index must reach every partition")
	}

	if !strings.Contains(call(h, "GET", "/calls/_stats", "").Body.String(), `"rows":2`) {
		t.Fatal("stats must sum the partitions")
	}

	expectStatus(t, call(h, "POST", "/calls/_watch", `{"consumer":"c"}`), http.StatusBadRequest)

	expectStatus(t, call(h, "POST", "/calls/_truncate", ""), http.StatusBadRequest)
	expectStatus(t, call(h, "POST", "/calls/_truncate?confirm=calls", ""), http.StatusOK)

	if got := strings.TrimSpace(call(h, "POST", "/calls/_count", "").Body.String()); got != `{"count":0}` {
		t.Fatalf("count after truncate = %s", got)
	}

	expectStatus(t, call(h, "DELETE", "/calls?confirm=calls", ""), http.StatusOK)
	expectStatus(t, call(h, "GET", "/calls", ""), http.StatusNotFound)
}

func TestPartitionRetention(t *testing.T) {
	srv, h := newHandler(t)

	_ = srv

	expectStatus(t, call(h, "PUT", "/logs", `{"time":"ts","partition_by":"day","retention":"2d"}`), http.StatusOK)

	now := time.Now().UTC()
	old := now.AddDate(0, 0, -10).Format(time.RFC3339)
	fresh := now.Format(time.RFC3339)

	expectStatus(t, call(h, "POST", "/logs/_bulk", `{"docs":[{"_id":"old","ts":"`+old+`"},{"_id":"new","ts":"`+fresh+`"}]}`), http.StatusOK)

	// The old partition is out of reads at once.
	if got := strings.TrimSpace(call(h, "POST", "/logs/_count", "").Body.String()); got != `{"count":1}` {
		t.Fatalf("count = %s", got)
	}

	if got := engine.PeriodOf("day", now.AddDate(0, 0, -10)); !strings.Contains(call(h, "GET", "/logs", "").Body.String(), got) {
		t.Fatalf("the old partition is still listed until the sweep: %s", call(h, "GET", "/logs", "").Body.String())
	}
}

func TestPeriodNames(t *testing.T) {
	at := time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC)

	for by, want := range map[string]string{"day": "2026-11-07", "week": "2026-w45", "month": "2026-11", "year": "2026"} {
		if got := engine.PeriodOf(by, at); got != want {
			t.Fatalf("%s = %s, want %s", by, got, want)
		}
	}
}

// seedYear puts 360 calls in 12 monthly partitions of 2025, one call every
// day at noon (ts unique), and moves call d000 (January) to July with an
// update: it stays in calls-2025-01.
func seedYear(t *testing.T) (http.Handler, []string) {
	t.Helper()

	_, h := newHandler(t)

	expectStatus(t, call(h, "PUT", "/calls", `{"time":"ts","indexes":["status"],"partition_by":"month"}`), http.StatusOK)

	start := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	docs := make([]string, 0, 360)

	type at struct {
		id string
		ts time.Time
	}

	var all []at

	for i := range 360 {
		ts := start.AddDate(0, 0, i)
		id := fmt.Sprintf("d%03d", i)
		status := []string{"answered", "missed", "failed"}[i%3]

		docs = append(docs, fmt.Sprintf(`{"_id":%q,"ts":%q,"status":%q}`, id, ts.Format(time.RFC3339), status))
		all = append(all, at{id, ts})
	}

	expectStatus(t, call(h, "POST", "/calls/_bulk", `{"docs":[`+strings.Join(docs, ",")+`]}`), http.StatusOK)

	for _, p := range []string{"calls-2025-01", "calls-2025-02", "calls-2025-06"} {
		expectStatus(t, call(h, "POST", "/"+p+"/_compact?wait=true", ``), http.StatusOK)
	}

	moved := time.Date(2025, 7, 15, 0, 0, 0, 0, time.UTC)

	expectStatus(t, call(h, "POST", "/calls/_update/d000", `{"update":{"$set":{"ts":"`+moved.Format(time.RFC3339)+`"}}}`), http.StatusOK)

	all[0].ts = moved

	slices.SortFunc(all, func(a, b at) int { return b.ts.Compare(a.ts) })

	byTimeDesc := make([]string, len(all))

	for i, a := range all {
		byTimeDesc[i] = a.id
	}

	return h, byTimeDesc
}

func explainOf(t *testing.T, h http.Handler, path, body string) map[string]any {
	t.Helper()

	rec := call(h, "POST", path, body)

	expectStatus(t, rec, http.StatusOK)

	var ex map[string]any

	if err := json.Unmarshal([]byte(rec.Header().Get("X-Ndb-Explain")), &ex); err != nil {
		t.Fatalf("explain %q: %v", rec.Header().Get("X-Ndb-Explain"), err)
	}

	return ex
}

func TestPartitionReadsSkipThePeriodsATimeRangeRulesOut(t *testing.T) {
	h, _ := seedYear(t)

	july := `"ts":{"$gte":"2025-07-01T00:00:00Z","$lt":"2025-08-01T00:00:00Z"}`

	if got := strings.TrimSpace(call(h, "POST", "/calls/_count", `{"query":{`+july+`}}`).Body.String()); got != `{"count":32}` {
		t.Fatalf("july count = %s, want 32 (31 days and the moved call)", got)
	}

	ex := explainOf(t, h, "/calls/_search", `{"query":{`+july+`},"count":true,"explain":true}`)

	if ex["collections"] != 2.0 || ex["collections_skipped"] != 10.0 {
		t.Fatalf("july read %v partitions and skipped %v, want 2 (july and january, which holds the moved call) and 10", ex["collections"], ex["collections_skipped"])
	}

	agg := call(h, "POST", "/calls/_aggregate", `{"pipeline":[{"$match":{`+july+`}},{"$group":{"_id":null,"n":{"$count":{}}}}]}`).Body.String()

	if !strings.Contains(agg, `"n":32`) {
		t.Fatalf("july aggregate = %s", agg)
	}

	if got := strings.TrimSpace(call(h, "POST", "/calls-*/_count", `{"query":{"ts":{"$gte":"2026-01-01T00:00:00Z"}}}`).Body.String()); got != `{"count":0}` {
		t.Fatalf("2026 count = %s", got)
	}
}

func TestPartitionReadsInTimeOrderStopEarly(t *testing.T) {
	h, byTimeDesc := seedYear(t)

	if got := ids(walk(t, h, "/calls/_search", `{"sort":{"ts":-1},"limit":25}`)); !slices.Equal(got, byTimeDesc) {
		t.Fatalf("desc pages: %d rows, first %v", len(got), got[:min(len(got), 6)])
	}

	byTimeAsc := slices.Clone(byTimeDesc)
	slices.Reverse(byTimeAsc)

	if got := ids(walk(t, h, "/calls-*/_search", `{"sort":{"ts":1},"limit":25}`)); !slices.Equal(got, byTimeAsc) {
		t.Fatalf("asc pages: %d rows, first %v", len(got), got[:min(len(got), 6)])
	}

	ex := explainOf(t, h, "/calls/_search", `{"query":{"status":"missed"},"sort":{"ts":-1},"limit":5,"explain":true}`)

	if ex["collections"] != 1.0 {
		t.Fatalf("the newest 5 read %v partitions, want 1", ex["collections"])
	}

	rows := rowsOf(t, call(h, "POST", "/calls/_search", `{"query":{"status":"missed"},"sort":{"ts":-1},"limit":5,"count":true}`).Body.String())

	if len(rows) != 5 {
		t.Fatalf("count page = %d rows", len(rows))
	}
}

// A page with no sort reads the partitions in name order and stops when it
// is full; a cursor walk still gives every match once, in order.
func TestPartitionPageWithNoSortStopsAtTheFirstPartitionsThatFillIt(t *testing.T) {
	h, _ := seedYear(t)

	ex := explainOf(t, h, "/calls/_search", `{"query":{"status":"failed"},"limit":2,"explain":true}`)

	if ex["collections"] != float64(1) || ex["collections_skipped"] != float64(11) {
		t.Fatalf("a page of 2 failed calls read %v partitions and skipped %v, want 1 and 11", ex["collections"], ex["collections_skipped"])
	}

	var (
		got   []string
		after string
	)

	for range 20 {
		body := `{"query":{"status":"failed"},"limit":25}`

		if after != "" {
			body = `{"query":{"status":"failed"},"limit":25,"after":"` + after + `"}`
		}

		rec := call(h, "POST", "/calls/_search", body)

		expectStatus(t, rec, http.StatusOK)

		for line := range strings.Lines(rec.Body.String()) {
			var doc struct {
				ID string `json:"_id"`
			}

			if err := json.Unmarshal([]byte(line), &doc); err != nil {
				t.Fatal(err)
			}

			got = append(got, doc.ID)
		}

		if after = rec.Header().Get("X-Ndb-Next"); after == "" {
			break
		}
	}

	var want []string

	for i := 2; i < 360; i += 3 {
		want = append(want, fmt.Sprintf("d%03d", i))
	}

	if !slices.Equal(got, want) {
		t.Fatalf("walk gave %d calls:\n%v\nwant %d:\n%v", len(got), got, len(want), want)
	}
}
