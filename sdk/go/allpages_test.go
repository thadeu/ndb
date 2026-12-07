package ndb

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// The daemon answers 100 rows to a search with no limit. All with no Limit
// follows the cursor to the last row; with a Limit it is one page.
func TestAllWithNoLimitReadsEveryPage(t *testing.T) {
	ctx := context.Background()
	db := openTest(t, daemon.unix)

	calls, err := Collection[Call](db, newColl())
	if err != nil {
		t.Fatal(err)
	}

	docs := make([]Call, 1250)

	for i := range docs {
		docs[i] = Call{CallID: fmt.Sprintf("c%04d", i), Status: "answered", TS: time.Date(2026, 11, 5, 0, 0, i, 0, time.UTC)}
	}

	if _, err := calls.InsertMany(ctx, docs); err != nil {
		t.Fatal(err)
	}

	all, err := calls.Query(Eq("status", "answered")).All(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(all) != 1250 {
		t.Fatalf("All with no limit: %d rows, want 1250", len(all))
	}

	page, err := calls.Query(Eq("status", "answered")).Limit(10).All(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(page) != 10 {
		t.Fatalf("All with Limit(10): %d rows, want 10", len(page))
	}
}
