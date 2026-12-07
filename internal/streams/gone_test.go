package streams

import (
	"context"
	"errors"
	"testing"
)

// A blocking read whose client left (its context is done) takes no entry:
// an append that wakes it after the client closed the connection leaves the
// entry for the next read, not in the PEL of a consumer that will never see
// it. The wake and the end of the context can come together; the read
// looks at the context before it takes entries.
func TestAReadWhoseClientLeftTakesNoEntry(t *testing.T) {
	s, stop := testService(t, t.TempDir(), nil)
	defer stop()

	ctx := context.Background()

	if _, err := s.Append(ctx, "jobs", []map[string]any{{"n": 0}}, AppendOptions{}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateGroup(ctx, "jobs", "g", "0", nil, false); err != nil {
		t.Fatal(err)
	}

	gone, cancel := context.WithCancel(ctx)
	cancel()

	rows, err := s.Read(gone, "jobs", "g", ReadOptions{Consumer: "gone", Count: 10, BlockMs: 1000})

	if !errors.Is(err, context.Canceled) || len(rows) != 0 {
		t.Fatalf("a read whose client left: %d rows, %v; want none and context.Canceled", len(rows), err)
	}

	rows, err = s.Read(ctx, "jobs", "g", ReadOptions{Consumer: "live", Count: 10})

	if err != nil || len(rows) != 1 {
		t.Fatalf("the next read: %d rows, %v; want the entry", len(rows), err)
	}
}
