package segment

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func shapedRows(from, n int) []Row {
	rows := make([]Row, n)

	for i := range rows {
		k := from + i
		id := fmt.Sprintf("id-%06d", k)
		doc := fmt.Sprintf(`{"_id":%q,"n":%d,"price":%d.5,"ok":%t,"who":{"name":"n%d","tags":["a","b"]}}`, id, k, k, k%2 == 0, k%7)
		rows[i] = Row{ID: id, V: 1, Seq: uint64(k + 1), Tx: uint64(k + 1), Raw: []byte(doc)}
	}

	return rows
}

// A compaction of segments with the same columns writes the merged segment
// with those columns: it does not read every document once more to find
// them. The file has the columns and the values of an encode that infers.
func TestEncodeWithTheSchemaOfTheSourcesReadsTheRowsOnce(t *testing.T) {
	a := encodeRows(t, shapedRows(0, 1500))
	b := encodeRows(t, shapedRows(1500, 1500))

	schema, ok := MergedSchema(a, b)
	if !ok {
		t.Fatal("two segments with the same columns: want a merged schema")
	}

	rows := shapedRows(0, 3000)
	passes := 0

	src := Rows(func(fn func(Row) error) error {
		passes++

		return RowsOf(rows)(fn)
	})

	var hinted, inferred bytes.Buffer

	got, err := encodeTo(&hinted, src, []string{"n"}, schema)
	if err != nil {
		t.Fatal(err)
	}

	if passes != 1 {
		t.Fatalf("%d passes over the rows with a schema, want 1", passes)
	}

	want, err := encodeTo(&inferred, RowsOf(rows), []string{"n"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("info with a schema %+v, inferred %+v", got, want)
	}

	if !bytes.Equal(hinted.Bytes(), inferred.Bytes()) {
		t.Fatal("the file written with the schema of the sources is not the file of an encode that infers")
	}
}

func TestMergedSchemaNeedsTheSameColumns(t *testing.T) {
	a := encodeRows(t, shapedRows(0, 50))

	other := shapedRows(50, 50)
	other[3].Raw = []byte(`{"_id":"id-000053","n":53,"extra":"x"}`)

	if _, ok := MergedSchema(a, encodeRows(t, other)); ok {
		t.Fatal("a segment with one more column: want no merged schema")
	}

	mixed := shapedRows(100, 50)
	mixed[3].Raw = []byte(`{"_id":"id-000103","n":"a string","price":1.5,"ok":true,"who":{"name":"n","tags":["a"]}}`)

	if _, ok := MergedSchema(a, encodeRows(t, mixed)); ok {
		t.Fatal("a segment with a column of two kinds: want no merged schema")
	}
}

// A value that does not have the kind of its column (the rules of the
// columns changed since the sources were written) stops the encode: the
// caller infers the columns, as before.
func TestEncodeWithASchemaStopsOnAValueOfAnotherKind(t *testing.T) {
	schema, ok := MergedSchema(encodeRows(t, shapedRows(0, 50)))
	if !ok {
		t.Fatal("want a schema")
	}

	rows := shapedRows(0, 50)
	rows[7].Raw = []byte(`{"_id":"id-000007","n":"seven","price":7.5,"ok":true,"who":{"name":"n0","tags":["a","b"]}}`)

	var buf bytes.Buffer

	if _, err := encodeTo(&buf, RowsOf(rows), nil, schema); !errors.Is(err, ErrSchemaDrift) {
		t.Fatalf("err = %v, want ErrSchemaDrift", err)
	}
}

// A seal writes the next documents with the columns of the last segment (a
// closed schema). A document with a new field, or with a value too large
// for its column, stops the encode: the columns are inferred, so the new
// field gets a column and the large value is not lost from its column.
func TestAClosedSchemaStopsOnANewPathOrAPathThatIsNoColumn(t *testing.T) {
	open, ok := MergedSchema(encodeRows(t, shapedRows(0, 50)))
	if !ok {
		t.Fatal("want a schema")
	}

	var buf bytes.Buffer

	if _, err := encodeTo(&buf, RowsOf(shapedRows(50, 50)), nil, open.Closed()); err != nil {
		t.Fatalf("rows of the same shape with a closed schema: %v", err)
	}

	added := shapedRows(50, 50)
	added[9].Raw = []byte(`{"_id":"id-000059","n":59,"price":59.5,"ok":true,"who":{"name":"n3","tags":["a","b"]},"extra":"new"}`)

	if _, err := encodeTo(&buf, RowsOf(added), nil, open.Closed()); !errors.Is(err, ErrSchemaDrift) {
		t.Fatalf("a new field with a closed schema: err = %v, want ErrSchemaDrift", err)
	}

	if _, err := encodeTo(&buf, RowsOf(added), nil, open); err != nil {
		t.Fatalf("a path that is no column with an open schema: %v", err)
	}

	large := shapedRows(50, 50)
	large[9].Raw = fmt.Appendf(nil, `{"_id":"id-000059","n":59,"price":59.5,"ok":true,"who":{"name":%q,"tags":["a","b"]}}`, bytes.Repeat([]byte("x"), maxValueBytes+1))

	for _, s := range []*Schema{open, open.Closed()} {
		if _, err := encodeTo(&buf, RowsOf(large), nil, s); !errors.Is(err, ErrSchemaDrift) {
			t.Fatalf("a value too large for its column: err = %v, want ErrSchemaDrift", err)
		}
	}
}
