package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/thadeu/ndb/internal/collection"
	"github.com/thadeu/ndb/internal/query"
)

// The answer envelope. A _search and an _aggregate answer the rows, and the
// page data (the cursor, the total, the plan) in headers. A client that
// reads only the body (a no-code tool, a curl piped to jq) asks for an
// envelope: one JSON object with the page data and the rows.
//
//	{"took_ms":5,"total":{"value":10000,"relation":"gte"},"next":"eyJz...",
//	 "plan":"index:status","examined":10234,"explain":{...},"rows":[...]}
//
// total is there with count, explain with "explain": true, next when there
// is a next page. The headers are sent as always. An error keeps its shape.

// envelopeType is the Accept value that asks for an envelope.
const envelopeType = "application/vnd.ndb+json"

// takeEnvelope reads the "envelope" key of a find or an aggregate body and
// takes it out: the parsers of the collection do not know it. on is true
// when the key is true, or when the Accept header asks for an envelope. A
// body that is not a JSON object goes on as is, for the parser to refuse.
func takeEnvelope(r *http.Request, body []byte, code string) ([]byte, bool, error) {
	on := strings.Contains(r.Header.Get("Accept"), envelopeType)

	if !bytes.Contains(body, []byte(`"envelope"`)) {
		return body, on, nil
	}

	var top map[string]json.RawMessage

	if json.Unmarshal(body, &top) != nil || top == nil {
		return body, on, nil
	}

	raw, ok := top["envelope"]
	if !ok {
		return body, on, nil
	}

	var asked bool

	if json.Unmarshal(raw, &asked) != nil {
		return nil, false, query.NewError(code, "envelope must be a boolean")
	}

	delete(top, "envelope")

	out, err := json.Marshal(top)
	if err != nil {
		return nil, false, err
	}

	return out, on || asked, nil
}

// writeEnvelope writes the page as one JSON object. The rows are written
// as they are, with no copy of the page into a value.
func writeEnvelope(w http.ResponseWriter, page collection.Page, tookMS int64) {
	head := map[string]any{"took_ms": tookMS, "plan": page.Plan, "examined": page.Examined}

	if page.Total != nil {
		head["total"] = map[string]any{"value": *page.Total, "relation": totalRelation(page.TotalGTE)}
	}

	if page.Next != "" {
		head["next"] = page.Next
	}

	if page.Explain != nil {
		head["explain"] = page.Explain
	}

	// {"took_ms":5,...} then ,"rows":[...]} in its place.
	out, err := json.Marshal(head)
	if err != nil {
		writeError(w, err)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	rows := jsonArray(page.Rows)

	out = append(out[:len(out)-1], `,"rows":`...)
	out = append(out, rows[:len(rows)-1]...)
	out = append(out, '}', '\n')

	_, _ = w.Write(out)
}
