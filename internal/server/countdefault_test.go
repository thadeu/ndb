package server_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A _search and an _aggregate that answer an envelope count by default, as
// a search of OpenSearch does: total is there with no count in the body.
// "count": false turns the count off, and a number N counts up to N. A read
// with no envelope does not change: it counts only with count.
func TestAnEnvelopeCountsByDefault(t *testing.T) {
	_, h := newHandler(t)

	docs := make([]string, 0, 30)

	for i := range 30 {
		docs = append(docs, fmt.Sprintf(`{"_id":"n%02d","tenant":"t%d","n":%d}`, i, i%3, i))
	}

	expectStatus(t, call(h, "POST", "/notes/_bulk", `{"docs":[`+strings.Join(docs, ",")+`]}`), http.StatusOK)

	for name, body := range map[string]string{"no count": `{"envelope":true,"query":{"tenant":"t1"},"limit":4}`, "count true": `{"envelope":true,"query":{"tenant":"t1"},"limit":4,"count":true}`} {
		rec := call(h, "POST", "/notes/_search", body)
		e := envelopeOf(t, rec)

		if e.Total == nil || e.Total.Value != 10 || e.Total.Relation != "eq" {
			t.Fatalf("%s: total = %+v, want 10 eq", name, e.Total)
		}

		if total := rec.Header().Get("X-Ndb-Total"); total != "10" {
			t.Fatalf("%s: X-Ndb-Total = %q, want 10", name, total)
		}
	}

	req := httptest.NewRequest("POST", "/notes/_search", strings.NewReader(""))
	req.Header.Set("Accept", "application/vnd.ndb+json")

	byHeader := httptest.NewRecorder()

	h.ServeHTTP(byHeader, req)

	if e := envelopeOf(t, byHeader); e.Total == nil || e.Total.Value != 30 {
		t.Fatalf("Accept header and an empty body: total = %+v, want 30", e.Total)
	}

	if e := envelopeOf(t, call(h, "POST", "/notes/_search", `{"envelope":true,"limit":4,"count":false}`)); e.Total != nil {
		t.Fatalf("count false: total = %+v, want none", e.Total)
	}

	if e := envelopeOf(t, call(h, "POST", "/notes/_search", `{"envelope":true,"limit":4,"count":5}`)); e.Total == nil || e.Total.Value != 5 || e.Total.Relation != "gte" {
		t.Fatalf("count 5: total = %+v, want 5 gte", e.Total)
	}

	group := `"pipeline":[{"$group":{"_id":"$tenant","n":{"$sum":1}}}]`

	if e := envelopeOf(t, call(h, "POST", "/notes/_aggregate", `{"envelope":true,`+group+`}`)); e.Total == nil || e.Total.Value != 3 {
		t.Fatalf("aggregate: total = %+v, want 3", e.Total)
	}

	if e := envelopeOf(t, call(h, "POST", "/notes/_aggregate", `{"envelope":true,"count":false,`+group+`}`)); e.Total != nil {
		t.Fatalf("aggregate with count false: total = %+v, want none", e.Total)
	}

	for _, path := range []string{"/notes/_search", "/notes/_aggregate"} {
		body := `{"limit":4}`

		if strings.HasSuffix(path, "_aggregate") {
			body = `{` + group + `}`
		}

		rec := call(h, "POST", path, body)

		expectStatus(t, rec, http.StatusOK)

		if total := rec.Header().Values("X-Ndb-Total"); len(total) != 0 {
			t.Fatalf("%s with no envelope: X-Ndb-Total = %q, want none", path, total)
		}
	}
}
