package server

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/thadeu/ndb/internal/query"
)

// DefaultLimit is the page of a _search or an _aggregate with no limit.
const DefaultLimit = 100

// pageWindow applies the page limits of the HTTP reads to body. With no
// limit, the page is DefaultLimit rows (the answer has the cursor of the
// next one). A limit is 1 to max, and skip + limit at most max: a client
// goes further with after, whose cost does not grow with the depth. A per
// search is not cut: it gives the first per.limit rows of each value. A
// body that is not a JSON object goes on as is, for the parser to refuse.
func pageWindow(body []byte, maxRows int, code string) ([]byte, error) {
	var top map[string]json.RawMessage

	if len(bytes.TrimSpace(body)) == 0 {
		top = map[string]json.RawMessage{}
	} else if json.Unmarshal(body, &top) != nil || top == nil {
		return body, nil
	}

	if _, ok := top["per"]; ok {
		return body, nil
	}

	var limit, skip int

	rawLimit, hasLimit := top["limit"]

	if hasLimit && json.Unmarshal(rawLimit, &limit) != nil {
		return body, nil
	}

	if raw, ok := top["skip"]; ok && json.Unmarshal(raw, &skip) != nil {
		return body, nil
	}

	switch {
	case hasLimit && (limit < 1 || limit > maxRows):
		return nil, query.NewError(code, "limit is 1 to %d: page further with after", maxRows)
	case skip > 0 && skip+pageOf(limit, hasLimit) > maxRows:
		return nil, query.NewError(code, "skip + limit is at most %d: page further with after", maxRows)
	case hasLimit:
		return body, nil
	}

	top["limit"] = json.RawMessage(strconv.Itoa(DefaultLimit))

	return json.Marshal(top)
}

// countByDefault makes a read that answers an envelope count its matches
// when its body has no count, as a search of OpenSearch tracks its total
// hits: "count": false turns the count off. A read with no envelope does
// not count by default, so the clients that read the headers pay no count. A body that is not a JSON object goes on as is, for
// the parser to refuse.
func countByDefault(body []byte) ([]byte, error) {
	var top map[string]json.RawMessage

	if json.Unmarshal(body, &top) != nil || top == nil {
		return body, nil
	}

	if _, ok := top["count"]; ok {
		return body, nil
	}

	top["count"] = json.RawMessage("true")

	return json.Marshal(top)
}

// totalRelation is X-Ndb-Total-Relation: "gte" when a capped count
// stopped over its number (the total is a floor), "eq" when it is exact.
func totalRelation(gte bool) string {
	if gte {
		return "gte"
	}

	return "eq"
}

// windowCode is the error code of a page limit of the route of path.
func windowCode(path string) string {
	if strings.HasSuffix(path, "/_aggregate") {
		return "invalid_pipeline"
	}

	return "invalid_query"
}

// pageOf is the rows of a page: the limit, or DefaultLimit with none.
func pageOf(limit int, set bool) int {
	if set {
		return limit
	}

	return DefaultLimit
}
