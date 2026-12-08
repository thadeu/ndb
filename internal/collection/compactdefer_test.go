package collection_test

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/collection"
)

// While writes fill the memtable faster than its seal size (a bulk load),
// the compaction waits: it would take the CPU that the seals need, and the
// writes wait for the seals. The small segments pile up, up to
// DeferredSegments, and are merged when the writes calm down.
func TestCompactionWaitsWhileWritesPressTheSeal(t *testing.T) {
	c := openSealed(t, t.TempDir(), collection.Config{SealBytes: 4 << 10, SealAge: time.Hour, SealTick: 5 * time.Millisecond, CompactMin: 3})

	var most atomic.Int64

	stop := make(chan struct{})
	watched := make(chan struct{})

	go func() {
		defer close(watched)

		for {
			select {
			case <-stop:
				return
			default:
			}

			most.Store(max(most.Load(), int64(c.Segments())))
			time.Sleep(time.Millisecond)
		}
	}()

	pad := strings.Repeat("x", 400)
	end := time.Now().Add(1500 * time.Millisecond)
	n := 0

	for time.Now().Before(end) {
		docs := make([][]byte, 20)

		for i := range docs {
			docs[i] = fmt.Appendf(nil, `{"_id":"p%07d","status":"s%d","pad":%q}`, n, n%4, pad)
			n++
		}

		if _, err := c.Insert(context.Background(), docs...); err != nil {
			t.Fatal(err)
		}
	}

	close(stop)
	<-watched

	if got := most.Load(); got < 8 {
		t.Fatalf("at most %d segments during the load: the compaction did not wait for the writes", got)
	}

	if got := most.Load(); got > collection.DeferredSegments+8 {
		t.Fatalf("%d segments during the load: over the limit of %d that starts the compaction again", got, collection.DeferredSegments)
	}

	deadline := time.Now().Add(10 * time.Second)

	for c.Segments() > 2 {
		if time.Now().After(deadline) {
			t.Fatalf("segments = %d after the load: the compaction did not start again", c.Segments())
		}

		time.Sleep(10 * time.Millisecond)
	}

	if c.Len() != n {
		t.Fatalf("len = %d, want %d", c.Len(), n)
	}
}
