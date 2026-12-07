package server_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func lines(body string) int {
	return len(strings.Fields(body))
}

// A _search or _aggregate with no limit answers a page of 100 rows and
// the cursor of the next one. A limit is 1 to 10 000, and skip + limit at
// most 10 000: a client goes further with after. A per search is not cut.
func TestAReadWithNoLimitAnswers100RowsAndALimitIsAtMost10000(t *testing.T) {
	_, h := newHandler(t)

	docs := make([]string, 250)

	for i := range docs {
		docs[i] = fmt.Sprintf(`{"_id":"d%03d","g":"g%d","n":%d}`, i, i%2, i)
	}

	expectStatus(t, call(h, "POST", "/items/_bulk", `{"docs":[`+strings.Join(docs, ",")+`]}`), http.StatusOK)

	rec := call(h, "POST", "/items/_search", `{"sort":{"n":1}}`)
	expectStatus(t, rec, http.StatusOK)

	if n := lines(rec.Body.String()); n != 100 || rec.Header().Get("X-Ndb-Next") == "" {
		t.Fatalf("no limit: %d rows, next %q; want 100 rows and a cursor", n, rec.Header().Get("X-Ndb-Next"))
	}

	seen := 100

	for next := rec.Header().Get("X-Ndb-Next"); next != ""; next = rec.Header().Get("X-Ndb-Next") {
		rec = call(h, "POST", "/items/_search", `{"sort":{"n":1},"after":"`+next+`"}`)
		expectStatus(t, rec, http.StatusOK)

		seen += lines(rec.Body.String())
	}

	if seen != 250 {
		t.Fatalf("the cursor walk gave %d rows, want 250", seen)
	}

	rec = call(h, "POST", "/items/_search", `{"limit":10000}`)
	expectStatus(t, rec, http.StatusOK)

	if n := lines(rec.Body.String()); n != 250 {
		t.Fatalf("limit 10000: %d rows, want 250", n)
	}

	for _, body := range []string{`{"limit":10001}`, `{"limit":0}`, `{"skip":9990,"limit":20}`} {
		rec = call(h, "POST", "/items/_search", body)
		expectStatus(t, rec, http.StatusBadRequest)

		if code := errorCode(t, rec); code != "invalid_query" || !strings.Contains(rec.Body.String(), "after") {
			t.Fatalf("%s: %s %s, want invalid_query that names after", body, code, rec.Body.String())
		}
	}

	rec = call(h, "POST", "/items/_search", `{"per":{"field":"g","limit":200}}`)
	expectStatus(t, rec, http.StatusOK)

	if n := lines(rec.Body.String()); n != 250 {
		t.Fatalf("per: %d rows, want 250 (per is not cut)", n)
	}

	group := `"pipeline":[{"$group":{"_id":"$n","c":{"$count":{}}}},{"$sort":{"_id":1}}]`

	rec = call(h, "POST", "/items/_aggregate", "{"+group+"}")
	expectStatus(t, rec, http.StatusOK)

	if n := lines(rec.Body.String()); n != 100 || rec.Header().Get("X-Ndb-Next") == "" {
		t.Fatalf("aggregate with no limit: %d rows, want 100 and a cursor", n)
	}

	rec = call(h, "POST", "/items/_aggregate", "{"+group+`,"limit":20000}`)
	expectStatus(t, rec, http.StatusBadRequest)

	if code := errorCode(t, rec); code != "invalid_pipeline" {
		t.Fatalf("aggregate limit 20000: %s, want invalid_pipeline", code)
	}
}
