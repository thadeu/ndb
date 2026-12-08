package engine

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/config"
)

// A compaction asked with StartCompact runs in the background: the call
// answers at once, a second call while it runs starts none, and the status
// tells when it ended and what it changed.
func TestStartCompactRunsInTheBackgroundOneAtATime(t *testing.T) {
	db, err := Open(config.Config{DataDir: t.TempDir(), AllowImplicit: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	defer db.Close()

	if _, err := db.Ensure(catalog.Def{Name: "posts"}); err != nil {
		t.Fatal(err)
	}

	c, err := db.Get("posts")
	if err != nil {
		t.Fatal(err)
	}

	if st := c.CompactStatus(); st.Running || st.StartedAt != nil {
		t.Fatalf("status before any compaction = %+v", st)
	}

	for seg := range 3 {
		docs := make([][]byte, 200)

		for i := range docs {
			docs[i] = fmt.Appendf(nil, `{"_id":"p%d-%04d","n":%d}`, seg, i, i)
		}

		if _, err := c.Insert(context.Background(), docs...); err != nil {
			t.Fatal(err)
		}

		if err := c.Seal(); err != nil {
			t.Fatal(err)
		}
	}

	first, done, started, err := c.StartCompact()
	if err != nil || !started || !first.Running || first.Before.Segments != 3 {
		t.Fatalf("start = %+v, started %v, %v", first, started, err)
	}

	second, same, again, err := c.StartCompact()
	if err != nil {
		t.Fatal(err)
	}

	// The first one may have ended already (600 rows): then the second call
	// starts one more, which is right. While it runs, it starts none.
	if !again && (same != done || !second.StartedAt.Equal(*first.StartedAt)) {
		t.Fatalf("a second start while one runs = %+v, want the one that runs", second)
	}

	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the compaction did not end")
	}

	<-same

	st := c.CompactStatus()

	if st.Running || st.EndedAt == nil || st.Error != "" || st.After.Segments != 1 || st.After.Bytes <= 0 {
		t.Fatalf("status after the compaction = %+v", st)
	}

	if c.Stats().Rows != 600 {
		t.Fatalf("rows = %d, want 600", c.Stats().Rows)
	}
}
