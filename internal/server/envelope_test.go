package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type envelope struct {
	TookMS *int64 `json:"took_ms"`
	Total  *struct {
		Value    int    `json:"value"`
		Relation string `json:"relation"`
	} `json:"total"`
	Next     string            `json:"next"`
	Plan     string            `json:"plan"`
	Examined *int              `json:"examined"`
	Explain  map[string]any    `json:"explain"`
	Rows     []json.RawMessage `json:"rows"`
}

func envelopeOf(t *testing.T, rec *httptest.ResponseRecorder) envelope {
	t.Helper()

	expectStatus(t, rec, http.StatusOK)

	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type = %q, want application/json", ct)
	}

	var e envelope

	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("the body is not an envelope: %v: %s", err, rec.Body.String())
	}

	return e
}

// With "envelope": true in the body, or Accept: application/vnd.ndb+json,
// a _search and an _aggregate answer one JSON object with the page data
// that the headers carry (took_ms, total, next, plan, examined, explain)
// and the rows: a client that reads only the body can page and show a
// total. The headers are still sent, and the answer with no envelope does
// not change.
func TestAnEnvelopePutsThePageDataInTheBody(t *testing.T) {
	_, h := newHandler(t)

	docs := make([]string, 0, 30)

	for i := range 30 {
		docs = append(docs, fmt.Sprintf(`{"_id":"n%02d","tenant":"t%d","n":%d}`, i, i%3, i))
	}

	expectStatus(t, call(h, "POST", "/notes/_bulk", `{"docs":[`+strings.Join(docs, ",")+`]}`), http.StatusOK)

	rec := call(h, "POST", "/notes/_search", `{"envelope":true,"query":{"tenant":"t1"},"sort":{"n":1},"limit":4,"count":true,"explain":true}`)
	e := envelopeOf(t, rec)

	if len(e.Rows) != 4 || !strings.Contains(string(e.Rows[0]), `"n01"`) {
		t.Fatalf("rows = %s", rec.Body.String())
	}

	if e.Total == nil || e.Total.Value != 10 || e.Total.Relation != "eq" {
		t.Fatalf("total = %+v, want 10 eq", e.Total)
	}

	if e.TookMS == nil || e.Examined == nil || e.Plan == "" || e.Next == "" || e.Explain == nil {
		t.Fatalf("envelope = %s", rec.Body.String())
	}

	if e.Next != rec.Header().Get("X-Ndb-Next") || e.Plan != rec.Header().Get("X-Ndb-Plan") || rec.Header().Get("X-Ndb-Total") != "10" {
		t.Fatalf("the headers do not carry the same page data: %v", rec.Header())
	}

	// The cursor of the body gives the next page, which counts by default.
	next := envelopeOf(t, call(h, "POST", "/notes/_search", fmt.Sprintf(`{"envelope":true,"query":{"tenant":"t1"},"sort":{"n":1},"limit":4,"after":%q}`, e.Next)))

	if len(next.Rows) != 4 || !strings.Contains(string(next.Rows[0]), `"n13"`) || next.Total == nil || next.Total.Value != 10 || next.Explain != nil {
		t.Fatalf("next page = %+v", next)
	}

	// A capped count says gte; the last page has no next.
	capped := envelopeOf(t, call(h, "POST", "/notes/_search", `{"envelope":true,"count":5,"limit":100}`))

	if capped.Total == nil || capped.Total.Value != 5 || capped.Total.Relation != "gte" || capped.Next != "" || len(capped.Rows) != 30 {
		t.Fatalf("capped = total %+v, next %q, %d rows", capped.Total, capped.Next, len(capped.Rows))
	}

	// An aggregate: the rows are the groups.
	groups := envelopeOf(t, call(h, "POST", "/notes/_aggregate", `{"envelope":true,"pipeline":[{"$group":{"_id":"$tenant","n":{"$count":{}}}},{"$sort":{"_id":1}}]}`))

	if len(groups.Rows) != 3 || !strings.Contains(string(groups.Rows[0]), `"t0"`) || groups.Examined == nil || *groups.Examined != 30 {
		t.Fatalf("aggregate = %+v", groups)
	}

	// The Accept header asks for it too, with no key in the body.
	req := httptest.NewRequest("POST", "/notes/_search", strings.NewReader(`{"limit":2}`))
	req.Header.Set("Accept", "application/vnd.ndb+json")

	byHeader := httptest.NewRecorder()

	h.ServeHTTP(byHeader, req)

	if got := envelopeOf(t, byHeader); len(got.Rows) != 2 || got.Next == "" {
		t.Fatalf("by the Accept header = %s", byHeader.Body.String())
	}

	// No envelope: the rows alone, as before; false is the same.
	for _, body := range []string{`{"limit":2}`, `{"envelope":false,"limit":2}`} {
		plain := httptest.NewRequest("POST", "/notes/_search", strings.NewReader(body))
		out := httptest.NewRecorder()

		h.ServeHTTP(out, plain)

		var rows []json.RawMessage

		if json.Unmarshal(out.Body.Bytes(), &rows) != nil || len(rows) != 2 {
			t.Fatalf("%s: with no envelope the body is the array of rows: %s", body, out.Body.String())
		}
	}

	// An error keeps its shape, and a wrong value is refused.
	if rec := call(h, "POST", "/notes/_search", `{"envelope":true,"limit":0}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("an error with an envelope = %d %s", rec.Code, rec.Body.String())
	}

	if rec := call(h, "POST", "/notes/_search", `{"envelope":"yes"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "envelope must be a boolean") {
		t.Fatalf("envelope: \"yes\" = %d %s", rec.Code, rec.Body.String())
	}

	if rec := call(h, "POST", "/notes/_aggregate", `{"envelope":1,"pipeline":[]}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_pipeline") {
		t.Fatalf("envelope: 1 on an aggregate = %d %s", rec.Code, rec.Body.String())
	}
}
