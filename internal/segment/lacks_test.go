package segment_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/thadeu/ndb/internal/segment"
)

// A segment tells when no document of it has a field: the field is no
// column, and it is not one of the paths that documents have with no column
// (a value too large, an object under an array). A filter on such a field
// then needs no read of the documents. A segment with no such record
// (written before this) says nothing.
func TestSegmentTellsThatNoDocumentHasAField(t *testing.T) {
	large := strings.Repeat("x", 5<<10)

	data, _ := encode(t, []segment.Row{
		row("a", 1, `{"_id":"a","status":"new","customer":{"email":"a@x","name":null},"tags":["t"],"items":[{"sku":"s1"}],"body":"`+large+`"}`),
		row("b", 2, `{"_id":"b","status":"paid","customer":{"email":"b@x"},"empty":[],"none":null,"body":"`+large+`"}`),
	})

	r, err := segment.Decode(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}

	defer r.Close()

	for path, want := range map[string]bool{
		"nope":            true,
		"customer. email": true,
		"customer.phone":  true,
		"status.deep":     true,
		"empty":           true,
		"none":            true,
		"customer.name":   true,

		"status":         false,
		"customer.email": false,
		"customer":       false,
		"tags":           false,
		"items":          false,
		"items.sku":      false,
		"body":           false,
		"_id":            false,
		"_v":             false,
	} {
		if got := r.Lacks(path); got != want {
			t.Errorf("Lacks(%q) = %v, want %v", path, got, want)
		}
	}
}
