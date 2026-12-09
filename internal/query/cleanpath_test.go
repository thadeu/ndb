package query

import (
	"encoding/json"
	"slices"
	"testing"
)

// A space around a part of a field path is a typo ("customer. kind" for
// "customer.kind"): no field of a document was found, and the search read
// every document to answer nothing. The parser takes the spaces around each
// part away, in the filter, the sort, the fields and per.
func TestSpacesAroundThePartsOfAFieldPathAreTakenAway(t *testing.T) {
	q, err := Parse([]byte(`{"query":{"customer. kind":"cpf"," status ":{"$in":["a"]},"$or":[{"a . b":1}]},"sort":{" issued_at":-1},"fields":["customer .email"],"per":{"field":" who ","limit":2}}`), Options{})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := q.Paths(), []string{"a.b", "customer.kind", "status"}; !slices.Equal(sorted(got), want) {
		t.Fatalf("filter paths = %q, want %q", got, want)
	}

	if q.Sort[0].Path != "issued_at" || q.Fields[0] != "customer.email" || q.Per.Field != "who" {
		t.Fatalf("sort %q, fields %q, per %q", q.Sort[0].Path, q.Fields, q.Per.Field)
	}

	var doc map[string]any

	if err := json.Unmarshal([]byte(`{"customer":{"kind":"cpf"},"status":"a","a":{"b":1}}`), &doc); err != nil {
		t.Fatal(err)
	}

	if !q.Match(doc) {
		t.Fatal("the document does not match")
	}

	// A space inside a name is part of the name.
	inner, err := Parse([]byte(`{"query":{"first name":"x"}}`), Options{})
	if err != nil || inner.Paths()[0] != "first name" {
		t.Fatalf("inner space: %v %q", err, inner.Paths())
	}

	// A part that is only spaces is an error, as an empty part is.
	if _, err := Parse([]byte(`{"query":{"customer. .kind":"x"}}`), Options{}); err == nil {
		t.Fatal("an empty part of a path was taken")
	}
}

func sorted(in []string) []string {
	out := slices.Clone(in)

	slices.Sort(out)

	return out
}
