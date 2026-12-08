package logging

import (
	"testing"
	"time"
)

// stuck is an output that never takes a byte: a stderr whose reader stopped
// (the log collector of a container that does not drain the pipe).
type stuck struct {
	entered chan struct{}
	release chan struct{}
}

func (s *stuck) Write(p []byte) (int, error) {
	select {
	case s.entered <- struct{}{}:
	default:
	}

	<-s.release

	return len(p), nil
}

// A log never blocks a request, also when the output is stuck: a 5xx (an
// ERROR line) waits a short time for its write and goes on, and the lines
// after it (the "slow request" of every query over slow_ms) are a copy
// into the buffer, as always. Before, the ERROR line waited for the output
// with the lock of the buffer, and every later line of every request
// waited for that lock: the queries ran and their answers never left.
func TestAsyncNeverBlocksOnAStuckOutput(t *testing.T) {
	out := &stuck{entered: make(chan struct{}, 1), release: make(chan struct{})}
	a := NewAsync(out, 0)
	a.errorWait = 50 * time.Millisecond

	defer close(out.release)

	write := func(line string) time.Duration {
		t.Helper()

		done := make(chan time.Duration, 1)
		start := time.Now()

		go func() {
			_, _ = a.Write([]byte(line))
			done <- time.Since(start)
		}()

		select {
		case d := <-done:
			return d
		case <-time.After(3 * time.Second):
			t.Fatalf("the write of %q did not return: a log line blocked on the output", line)

			return 0
		}
	}

	write("level=INFO msg=first\n")

	select {
	case <-out.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the flusher did not write the first line")
	}

	if d := write("level=ERROR msg=\"a 5xx\"\n"); d < 40*time.Millisecond {
		t.Fatalf("the ERROR line returned in %s: it did not wait for its write", d)
	}

	for range 100 {
		if d := write("level=WARN msg=\"slow request\"\n"); d > 20*time.Millisecond {
			t.Fatalf("a WARN line took %s behind a stuck output", d)
		}
	}

	if d := write("level=ERROR msg=\"one more 5xx\"\n"); d > time.Second {
		t.Fatalf("the second ERROR line took %s", d)
	}
}
