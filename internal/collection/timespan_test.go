package collection_test

import (
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/collection"
)

func instant(s string) int64 {
	t, _ := time.Parse(time.RFC3339, s)

	return t.UnixNano()
}

func checkSpan(t *testing.T, got func() (int64, int64, bool), lo, hi string) {
	t.Helper()

	l, h, ok := got()

	if !ok || l != instant(lo) || h != instant(hi) {
		t.Fatalf("span = %v %v %v, want %s .. %s", time.Unix(0, l).UTC(), time.Unix(0, h).UTC(), ok, lo, hi)
	}
}

// TestTimeSpanCoversSegmentsAndMemtable checks that the span holds every
// instant of the time field: of the segments, of the memtable, after a
// reopen (the WAL replay) and after an update that moves a document out
// of the period of its partition.
func TestTimeSpanCoversSegmentsAndMemtable(t *testing.T) {
	root := t.TempDir()
	def := catalog.Def{Name: "calls", Time: "ts"}
	c := openData(t, root, def)

	sealBatch(t, c, []string{
		`{"_id":"a","ts":"2026-01-05T00:00:00Z"}`,
		`{"_id":"b","ts":"2026-01-20T00:00:00Z"}`,
	})

	checkSpan(t, c.TimeSpan, "2026-01-05T00:00:00Z", "2026-01-20T00:00:00Z")

	bulk(t, c, []string{`{"_id":"c","ts":"2026-01-25T00:00:00Z"}`})

	checkSpan(t, c.TimeSpan, "2026-01-05T00:00:00Z", "2026-01-25T00:00:00Z")

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	c = openData(t, root, def)
	t.Cleanup(func() { c.Close() })

	checkSpan(t, c.TimeSpan, "2026-01-05T00:00:00Z", "2026-01-25T00:00:00Z")

	if _, err := c.Update(ctx, []byte(`{"_id":"a","$set":{"ts":"2026-03-01T00:00:00Z"}}`), collection.UpdateOpts{}); err != nil {
		t.Fatal(err)
	}

	checkSpan(t, c.TimeSpan, "2026-01-05T00:00:00Z", "2026-03-01T00:00:00Z")
}

func TestTimeSpanIsUnknownForADocumentWithoutTime(t *testing.T) {
	c := openData(t, t.TempDir(), catalog.Def{Name: "calls", Time: "ts"})
	t.Cleanup(func() { c.Close() })

	bulk(t, c, []string{`{"_id":"a","ts":"2026-01-05T00:00:00Z"}`, `{"_id":"b"}`})

	if _, _, ok := c.TimeSpan(); ok {
		t.Fatal("a span over a document without time")
	}
}
