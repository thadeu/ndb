package logging

import (
	"bytes"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Defaults of Async.
const (
	// AsyncMax is the most bytes that wait in memory. A line that does not
	// fit is dropped and counted: a log never blocks a request.
	AsyncMax = 4 << 20

	// asyncFlushAt wakes the flusher before its tick when this many bytes
	// wait.
	asyncFlushAt = 64 << 10

	// asyncEvery is the longest time a line waits in memory.
	asyncEvery = 100 * time.Millisecond

	// asyncErrorWait is the longest an ERROR line waits for its write, and
	// asyncCloseWait the longest Close waits for the last block.
	asyncErrorWait = time.Second
	asyncCloseWait = 2 * time.Second
)

// Async is an io.Writer that keeps the lines in memory and writes them to
// out from one goroutine, in large blocks. A Write is a copy into a buffer:
// no system call, so a debug log does not slow the requests.
//
//   - The lines keep their order.
//   - An ERROR line wakes the goroutine and waits for its write, so the
//     line before an exit (a WAL failure) is not lost. It waits at most
//     asyncErrorWait: when out is stuck (a stderr that nothing reads), the
//     request goes on.
//   - Only the goroutine writes to out, and no Write holds a lock while
//     out is written: a stuck out blocks no request.
//   - When max bytes wait, new lines are dropped; after the next block, a
//     WARN line gives how many.
//   - Close writes what waits and stops the goroutine.
type Async struct {
	out io.Writer
	max int

	// mu guards buf, spare, in, written, flushed and closed. It is never
	// held while out is written.
	mu    sync.Mutex
	buf   []byte
	spare []byte

	// in is the bytes taken so far and written the bytes given to out;
	// flushed is closed, and made again, after each block.
	in      uint64
	written uint64
	flushed chan struct{}
	closed  bool

	// wmu orders the writes to out: the goroutine, then Close and the
	// writes after it.
	wmu sync.Mutex

	dropped atomic.Int64

	wake chan struct{}
	stop chan struct{}
	done chan struct{}

	closeOnce sync.Once
	errorWait time.Duration
}

// NewAsync starts the goroutine that writes to out. max <= 0 is AsyncMax.
func NewAsync(out io.Writer, max int) *Async {
	if max <= 0 {
		max = AsyncMax
	}

	a := &Async{
		out:       out,
		max:       max,
		buf:       make([]byte, 0, asyncFlushAt),
		flushed:   make(chan struct{}),
		wake:      make(chan struct{}, 1),
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		errorWait: asyncErrorWait,
	}

	go a.loop()

	return a
}

// Write keeps a copy of p. It never waits for out, except an ERROR line,
// for errorWait at most.
func (a *Async) Write(p []byte) (int, error) {
	urgent := isError(p)

	a.mu.Lock()

	// An ERROR line may pass max, up to twice: while out is stuck, the
	// buffer still has a limit.
	limit := a.max

	if urgent {
		limit = 2 * a.max
	}

	if len(a.buf)+len(p) > limit {
		a.mu.Unlock()
		a.dropped.Add(1)

		return len(p), nil
	}

	a.buf = append(a.buf, p...)
	a.in += uint64(len(p))

	target := a.in
	full := len(a.buf) >= asyncFlushAt
	closed := a.closed

	a.mu.Unlock()

	if closed {
		a.flush()

		return len(p), nil
	}

	if full || urgent {
		a.poke()
	}

	if urgent {
		a.wait(target, a.errorWait)
	}

	return len(p), nil
}

// poke wakes the goroutine.
func (a *Async) poke() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// wait returns when the bytes up to target were given to out, or after d.
func (a *Async) wait(target uint64, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()

	for {
		a.mu.Lock()
		ok, ch := a.written >= target, a.flushed
		a.mu.Unlock()

		if ok {
			return
		}

		select {
		case <-ch:
		case <-timer.C:
			return
		}
	}
}

// Flush writes what waits now. It waits for the write asyncCloseWait at
// most.
func (a *Async) Flush() {
	a.mu.Lock()
	target, closed := a.in, a.closed
	a.mu.Unlock()

	if closed {
		a.flush()

		return
	}

	a.poke()
	a.wait(target, asyncCloseWait)
}

// Close writes what waits and stops the goroutine. It is safe to call more
// than once; a Write after Close is written at once. When out is stuck,
// Close gives up after asyncCloseWait.
func (a *Async) Close() error {
	a.closeOnce.Do(func() {
		close(a.stop)

		select {
		case <-a.done:
		case <-time.After(asyncCloseWait):
			return
		}

		a.mu.Lock()
		a.closed = true
		a.mu.Unlock()
	})

	a.mu.Lock()
	closed := a.closed
	a.mu.Unlock()

	if closed {
		a.flush()
	}

	return nil
}

func (a *Async) loop() {
	defer close(a.done)

	tick := time.NewTicker(asyncEvery)

	defer tick.Stop()

	for {
		select {
		case <-a.stop:
			return
		case <-tick.C:
		case <-a.wake:
		}

		a.flush()
	}
}

// flush takes the waiting lines and writes them in one call. It runs on
// the goroutine, or after it ended; a.mu is not held while out is written.
func (a *Async) flush() {
	a.wmu.Lock()
	defer a.wmu.Unlock()

	a.mu.Lock()

	block, upTo := a.buf, a.in
	a.buf, a.spare = a.spare[:0], nil

	a.mu.Unlock()

	if len(block) > 0 {
		_, _ = a.out.Write(block)
	}

	// The lines were dropped after the block, so the warning comes after it.
	if n := a.dropped.Swap(0); n > 0 {
		fmt.Fprintf(a.out, "level=WARN msg=\"log lines dropped: the log buffer was full\" lines=%d\n", n)
	}

	a.mu.Lock()

	a.written = upTo

	close(a.flushed)
	a.flushed = make(chan struct{})

	// The block is the next spare buffer, unless it grew too large to keep.
	if cap(block) <= 2*asyncFlushAt {
		a.spare = block[:0]
	}

	a.mu.Unlock()
}

// isError tells whether a text or JSON slog line has the ERROR level. The
// level is near the start of the line.
func isError(p []byte) bool {
	head := p[:min(len(p), 96)]

	return bytes.Contains(head, []byte("level=ERROR")) || bytes.Contains(head, []byte(`"level":"ERROR"`))
}
