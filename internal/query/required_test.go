package query

import (
	"encoding/json"
	"slices"
	"testing"
)

// Required gives the fields that a document must have to match: a segment
// that has the field in no document is then skipped with no read. A
// condition that a missing field, a null or an empty array satisfies is not
// one of them ($exists: true is satisfied by a null), and neither is a
// condition under $or or $not.
func TestRequired(t *testing.T) {
	cases := []struct {
		where string
		want  []string
	}{
		{`{"a":"x"}`, []string{"a"}},
		{`{"a":{"$regex":"x"}}`, []string{"a"}},
		{`{"customer. email":{"$regex":"vieira"}}`, []string{"customer. email"}},
		{`{"a":{"$gt":1},"b.c":{"$in":["x","y"]}}`, []string{"a", "b.c"}},
		{`{"$and":[{"a":1},{"b":{"$regex":"^x"}}]}`, []string{"a", "b"}},
		{`{"a":{"$gte":1,"$ne":5}}`, []string{"a"}},

		{`{}`, nil},
		{`{"a":null}`, nil},
		{`{"a":{"$ne":"x"}}`, nil},
		{`{"a":{"$nin":["x"]}}`, nil},
		{`{"a":{"$exists":false}}`, nil},
		{`{"a":{"$exists":true}}`, nil},
		{`{"a":{"$in":["x",null]}}`, nil},
		{`{"a":[]}`, nil},
		{`{"a":{}}`, nil},
		{`{"a":{"b":null}}`, nil},
		{`{"a":["x"]}`, nil},
		{`{"$or":[{"a":1},{"b":2}]}`, nil},
		{`{"$not":{"a":1}}`, nil},
		{`{"a":1,"$or":[{"b":2},{"c":3}]}`, []string{"a"}},
	}

	for _, tc := range cases {
		var m map[string]any

		if err := json.Unmarshal([]byte(tc.where), &m); err != nil {
			t.Fatal(err)
		}

		q, err := ParseWhere(m, Options{})
		if err != nil {
			t.Fatalf("%s: %v", tc.where, err)
		}

		got := q.Required()

		slices.Sort(got)

		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: required %q, want %q", tc.where, got, tc.want)
		}
	}
}
