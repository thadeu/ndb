package ndb

import "testing"

// The daemon answers 100 rows to a search with no limit. A Range or a
// RevRange with count 0 gives every entry, as XRANGE with no COUNT.
func TestStreamRangeWithNoCountGivesEveryEntry(t *testing.T) {
	s, ctx := testStream(t)

	docs := make([]SOrder, 1250)

	for i := range docs {
		docs[i] = SOrder{Order: i}
	}

	if _, err := s.AppendMany(ctx, docs); err != nil {
		t.Fatal(err)
	}

	all, err := s.Range(ctx, "-", "+", 0)
	if err != nil {
		t.Fatal(err)
	}

	if len(all) != 1250 || all[0].Doc.Order != 0 || all[1249].Doc.Order != 1249 {
		t.Fatalf("Range: %d entries, want 1250 in order", len(all))
	}

	rev, err := s.RevRange(ctx, "+", "-", 0)
	if err != nil {
		t.Fatal(err)
	}

	if len(rev) != 1250 || rev[0].Doc.Order != 1249 {
		t.Fatalf("RevRange: %d entries, want 1250 newest first", len(rev))
	}

	if five, err := s.Range(ctx, "-", "+", 5); err != nil || len(five) != 5 {
		t.Fatalf("Range count 5: %d entries, %v", len(five), err)
	}
}
