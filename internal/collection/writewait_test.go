package collection_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/collection"
)

// waitSpy is an observer of the writer that also sees the waits for room.
type waitSpy struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (s *waitSpy) Committed(int, time.Duration) {}

func (s *waitSpy) Fsynced(time.Duration) {}

func (s *waitSpy) Waited(d time.Duration) {
	s.mu.Lock()
	s.waits = append(s.waits, d)
	s.mu.Unlock()
}

func (s *waitSpy) count() int {
	s.mu.Lock()

	defer s.mu.Unlock()

	return len(s.waits)
}

type lineKey struct{}

const waitSeal = 4 << 10

// fillTo writes small documents until the memtable holds want bytes. The
// seal must be held, so the memtable only grows.
func fillTo(t *testing.T, c *collection.Collection, want int64) {
	t.Helper()

	for i := 0; collection.MemBytes(c) < want; i++ {
		bulk(t, c, []string{fmt.Sprintf(`{"_id":"f%06d-%d","status":"ok","pad":"%0100d"}`, i, want, i)})
	}
}

// The writes held by a full memtable tried again every 2 ms with no order:
// one of them could lose its turn many times and wait far longer than the
// others. They now pass in the order they came, and each wait is given to
// the observer.
func TestHeldWritesPassInTheOrderTheyCame(t *testing.T) {
	const writers = 8

	spy := &waitSpy{}
	c := openSealed(t, t.TempDir(), collection.Config{SealBytes: waitSeal, SealAge: time.Hour, SealTick: 5 * time.Millisecond, Observer: spy})

	release := collection.HoldSeal(c)

	defer release()

	fillTo(t, c, 2*waitSeal)

	var (
		mu    sync.Mutex
		order []int
		wg    sync.WaitGroup
	)

	collection.SetRoomHook(c, func(ctx context.Context) {
		if n, ok := ctx.Value(lineKey{}).(int); ok {
			mu.Lock()
			order = append(order, n)
			mu.Unlock()
		}
	})

	before := spy.count()

	for i := range writers {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if err := collection.WaitRoom(c, context.WithValue(context.Background(), lineKey{}, i), 100); err != nil {
				t.Error(err)
			}
		}()

		for collection.HeldWrites(c) < int64(i+1) {
			time.Sleep(time.Millisecond)
		}

		time.Sleep(2 * time.Millisecond)
	}

	mu.Lock()
	early := len(order)
	mu.Unlock()

	if early != 0 {
		t.Fatalf("%d writes passed a memtable at twice its seal size", early)
	}

	release()
	wg.Wait()

	want := make([]int, writers)

	for i := range want {
		want[i] = i
	}

	if !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}

	if got := spy.count() - before; got != writers {
		t.Fatalf("the observer saw %d waits, want %d", got, writers)
	}
}

// Between its seal size and the hold, a memtable slows each write by the
// time the last seals need for the bytes of the write, more as it fills:
// the writes come down to the speed of the seals and do not stop at once.
func TestAWriteOverTheSealSizeIsSlowedNotStopped(t *testing.T) {
	spy := &waitSpy{}
	c := openSealed(t, t.TempDir(), collection.Config{SealBytes: waitSeal, SealAge: time.Hour, SealTick: 5 * time.Millisecond, Observer: spy})

	// Under the seal size a write does not wait, and the observer sees none.
	began := time.Now()

	if err := collection.WaitRoom(c, context.Background(), 1<<20); err != nil {
		t.Fatal(err)
	}

	if took := time.Since(began); took > 20*time.Millisecond || spy.count() != 0 {
		t.Fatalf("a write to an empty memtable took %s, %d waits", took, spy.count())
	}

	release := collection.HoldSeal(c)

	defer release()

	fillTo(t, c, waitSeal+waitSeal/2)
	collection.SetSealRate(c, 1000)

	// Half way to the hold: 100 bytes at 1000 bytes a second, times a half.
	began = time.Now()

	if err := collection.WaitRoom(c, context.Background(), 100); err != nil {
		t.Fatal(err)
	}

	if took := time.Since(began); took < 40*time.Millisecond || took > 900*time.Millisecond {
		t.Fatalf("the write waited %s, want about 50 ms", took)
	}

	// A client that goes away does not wait.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)

	defer cancel()

	if err := collection.WaitRoom(c, ctx, 1<<20); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline of the caller", err)
	}
}

func TestBrakeFor(t *testing.T) {
	const size = 1000

	for _, tc := range []struct {
		name               string
		n, mem, size, rate int64
		want               time.Duration
	}{
		{"under the seal size", 500, 900, size, 1000, 0},
		{"no seal measured yet", 500, 1500, size, 0, 0},
		{"a write of unknown size", 0, 1500, size, 1000, 0},
		{"half way", 500, 1500, size, 1000, 250 * time.Millisecond},
		{"at the hold", 500, 2000, size, 1000, 500 * time.Millisecond},
		{"past the hold", 500, 5000, size, 1000, 500 * time.Millisecond},
		{"never over the cap", 1 << 30, 1900, size, 1000, collection.MaxBrake},
	} {
		if got := collection.BrakeFor(tc.n, tc.mem, tc.size, tc.rate); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
