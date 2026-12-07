package ndb

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A search with "count": N counts up to N: over it, Total is N and
// TotalRelation is "gte". With "count": true, the total is exact ("eq").
func TestSearchWithACountUpToANumber(t *testing.T) {
	ctx := context.Background()
	db := openTest(t, daemon.unix)

	calls, err := Collection[Call](db, newColl())
	if err != nil {
		t.Fatal(err)
	}

	docs := make([]Call, 20)

	for i := range docs {
		docs[i] = Call{CallID: fmt.Sprintf("c%02d", i), Status: "answered", TS: time.Date(2026, 11, 5, 0, 0, i, 0, time.UTC)}
	}

	if _, err := calls.InsertMany(ctx, docs); err != nil {
		t.Fatal(err)
	}

	res, err := calls.Search(ctx, []byte(`{"limit":1,"count":5}`))
	if err != nil {
		t.Fatal(err)
	}

	if res.Total != 5 || res.TotalRelation != "gte" {
		t.Fatalf("count 5: %d %q, want 5 gte", res.Total, res.TotalRelation)
	}

	if res, err = calls.Search(ctx, []byte(`{"limit":1,"count":true}`)); err != nil || res.Total != 20 || res.TotalRelation != "eq" {
		t.Fatalf("count true: %d %q %v, want 20 eq", res.Total, res.TotalRelation, err)
	}
}
