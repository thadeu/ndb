package segment_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/thadeu/ndb/internal/segment"
)

// TestKeysRangeDescIsRangeReversed checks RangeDesc against Range, over
// many blocks, repeated keys and every kind of bound.
func TestKeysRangeDescIsRangeReversed(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))

	var entries []segment.KeyEntry

	for row := range 1500 {
		entries = append(entries, segment.KeyEntry{Key: []byte(fmt.Sprintf("k%03d", r.IntN(200))), Row: row})
	}

	k := writeKeys(t, entries, false, false)

	bound := func() []byte {
		if r.IntN(5) == 0 {
			return nil
		}

		return []byte(fmt.Sprintf("k%03d", r.IntN(210)))
	}

	for range 300 {
		lo, hi := bound(), bound()
		loIncl, hiIncl := r.IntN(2) == 0, r.IntN(2) == 0

		var asc, desc []string

		err := k.Range(lo, hi, loIncl, hiIncl, func(e segment.KeyEntry) bool {
			asc = append(asc, fmt.Sprintf("%s/%d", e.Key, e.Row))

			return true
		})
		if err != nil {
			t.Fatal(err)
		}

		err = k.RangeDesc(lo, hi, loIncl, hiIncl, func(e segment.KeyEntry) bool {
			desc = append(desc, fmt.Sprintf("%s/%d", e.Key, e.Row))

			return true
		})
		if err != nil {
			t.Fatal(err)
		}

		slices.Reverse(desc)

		if !slices.Equal(asc, desc) {
			t.Fatalf("lo=%s(%v) hi=%s(%v): desc reversed differs (%d vs %d entries)", lo, loIncl, hi, hiIncl, len(desc), len(asc))
		}
	}
}

func TestKeysRangeDescStops(t *testing.T) {
	var entries []segment.KeyEntry

	for row := range 400 {
		entries = append(entries, segment.KeyEntry{Key: []byte(fmt.Sprintf("k%04d", row)), Row: row})
	}

	k := writeKeys(t, entries, false, false)

	var got []int

	err := k.RangeDesc(nil, []byte("k0300"), true, false, func(e segment.KeyEntry) bool {
		got = append(got, e.Row)

		return len(got) < 3
	})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got, []int{299, 298, 297}) {
		t.Fatalf("got %v", got)
	}
}
