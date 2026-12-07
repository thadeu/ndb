package segment_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/thadeu/ndb/internal/segment"
)

func TestSegmentKnowsWhetherItsRowsAreInInsertionOrder(t *testing.T) {
	build := func(seqs ...uint64) segment.Reader {
		rows := []segment.Row{{ID: "gone", Del: true, Tx: 9}}

		for i, s := range seqs {
			rows = append(rows, segment.Row{ID: fmt.Sprintf("d%d", i), V: 1, Seq: s, Tx: s, Raw: []byte(fmt.Sprintf(`{"_id":"d%d","n":%d}`, i, s))})
		}

		data, _, err := segment.NewWriter().Encode(rows, nil)
		if err != nil {
			t.Fatal(err)
		}

		r, err := segment.Decode(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}

		return r
	}

	if !build(1, 2, 5, 9).InsertionOrder() {
		t.Fatal("rows 1, 2, 5, 9: want insertion order")
	}

	if build(1, 5, 2, 9).InsertionOrder() {
		t.Fatal("rows 1, 5, 2, 9: want no insertion order")
	}

	if lo, hi, ok := build(7, 3, 12, 5).SeqRange(0); !ok || lo > 3 || hi != 12 {
		t.Fatalf("seq range %d..%d %v, want at most 3..12", lo, hi, ok)
	}
}
