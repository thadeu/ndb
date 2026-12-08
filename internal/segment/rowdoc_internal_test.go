package segment

import (
	"bytes"
	"testing"

	"github.com/thadeu/ndb/internal/jsondoc"
)

// A row that comes with its document decoded (a compaction decodes it for
// the key files) gives the file of a row that the encoder decodes.
func TestEncodeUsesTheDecodedDocumentOfARow(t *testing.T) {
	rows := shapedRows(0, 2000)
	decoded := make([]Row, len(rows))

	for i, r := range rows {
		m, err := jsondoc.Decode(r.Raw)
		if err != nil {
			t.Fatal(err)
		}

		decoded[i] = r
		decoded[i].Doc = m
	}

	var a, b bytes.Buffer

	if _, err := encodeTo(&a, RowsOf(rows), []string{"n"}, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := encodeTo(&b, RowsOf(decoded), []string{"n"}, nil); err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("the file of rows with a decoded document is not the file of rows with the bytes only")
	}
}
