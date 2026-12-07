package collection_test

import (
	"fmt"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
)

// A snapshot (backup, replication) gives the rows in insertion order, also
// from a segment that a compaction ordered by cluster_by.
func TestSnapshotOfAClusteredSegmentIsInInsertionOrder(t *testing.T) {
	c := openData(t, t.TempDir(), catalog.Def{Name: "notes", ClusterBy: "tenant"})

	defer c.Close()

	sealBatch(t, c, rangeDocs(0, 3000, func(i int) string {
		return fmt.Sprintf(`{"_id":"n%04d","tenant":"t%d"}`, i, i%7)
	}))

	if err := c.Compact(); err != nil {
		t.Fatal(err)
	}

	_, snap, err := c.WALMarkSnapshot()
	if err != nil {
		t.Fatal(err)
	}

	defer snap.Close()

	var (
		n    int
		last uint64
	)

	err = snap.Each(func(d collection.SnapshotDoc) error {
		if want := fmt.Sprintf("n%04d", n); d.ID != want || d.Seq <= last {
			t.Fatalf("row %d: %s at seq %d after %d, want %s", n, d.ID, d.Seq, last, want)
		}

		n++
		last = d.Seq

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if n != 3000 {
		t.Fatalf("%d rows, want 3000", n)
	}
}
