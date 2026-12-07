// Package prio gives the CPU to short requests first.
//
// On a server of one or two CPUs a scan of the whole collection and a get
// by an index share the CPU. Without a priority the get waits for slices
// of the scan, and a 1 ms request answers in 100 ms. So every request
// starts in the foreground, and a request that has read more than Budget
// rows is demoted to the background. A short request ends before its
// budget and is never demoted: there is nothing to guess. The budget
// counts rows, not time: on a busy server a short query takes longer, but
// does not read more. A row group skipped by its zone map costs nothing.
//
// At each step a background request goes to the back of the queue of the
// Go scheduler, so a request that just arrived runs before the next row
// group; and it waits while the foreground requests use every CPU, at most
// MaxPause at a time, so a scan always goes on.
package prio

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

// Budget is the rows a request reads in the foreground before it is
// demoted: 64 row groups, some 10 ms of CPU.
var Budget int64 = 64 << 10

// MaxPause is the longest one Step of a background request waits for the
// foreground.
var MaxPause = 10 * time.Millisecond

// The states of a task.
const (
	foreground int32 = iota
	background
	ended
)

// Task is the priority of one request.
type Task struct {
	rows     atomic.Int64
	state    atomic.Int32
	onDemote func(context.Context) error
	demoted  sync.Once
	err      error
}

type taskKey struct{}

// fg counts the foreground tasks; idle is closed when it drops to 0.
var (
	mu   sync.Mutex
	fg   int64
	idle = closed()

	// procs is the CPUs the tasks share; 0 reads GOMAXPROCS (tests set it).
	procs atomic.Int64
)

func closed() chan struct{} {
	ch := make(chan struct{})
	close(ch)

	return ch
}

// Start puts a request in the foreground. onDemote, when set, runs once
// when the request is demoted (the server moves it to the scan lane); its
// error stops the request. end ends the task.
func Start(ctx context.Context, onDemote func(context.Context) error) (context.Context, func()) {
	t := &Task{onDemote: onDemote}

	addForeground(1)

	end := func() {
		if t.state.Swap(ended) == foreground {
			addForeground(-1)
		}
	}

	return context.WithValue(ctx, taskKey{}, t), end
}

// Background marks work that is never in the foreground, such as a seal or
// a compaction: its Steps wait for the foreground from the start.
func Background(ctx context.Context) context.Context {
	t := &Task{}
	t.state.Store(background)

	return context.WithValue(ctx, taskKey{}, t)
}

// Step is a point where a scan that read rows more rows may give the CPU
// away. It gives the error of the context (or of the demotion) and checks
// the budget of the task; a background task waits there while the
// foreground tasks use every CPU.
func Step(ctx context.Context, rows int) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	t, _ := ctx.Value(taskKey{}).(*Task)

	if t == nil {
		return nil
	}

	if t.state.Load() == foreground {
		if t.rows.Add(int64(rows)) <= Budget {
			return nil
		}

		if err := t.demote(ctx); err != nil {
			return err
		}
	}

	return wait(ctx)
}

// demote moves the task to the background, once, whatever the number of
// goroutines that step for it.
func (t *Task) demote(ctx context.Context) error {
	t.demoted.Do(func() {
		if !t.state.CompareAndSwap(foreground, background) {
			return
		}

		addForeground(-1)

		if t.onDemote != nil {
			t.err = t.onDemote(ctx)
		}
	})

	return t.err
}

// wait gives the CPU away, and pauses while the foreground tasks are as
// many as the CPUs: with fewer, a background task runs on a CPU they leave
// free.
func wait(ctx context.Context) error {
	// To the back of the queue of the scheduler: a request that arrived
	// during the last row group runs first. With CPU-bound goroutines
	// always ready, the scheduler would let it wait for whole time slices.
	runtime.Gosched()

	mu.Lock()
	n, ch := fg, idle
	mu.Unlock()

	if n < cpus() {
		return nil
	}

	timer := time.NewTimer(MaxPause)
	defer timer.Stop()

	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
		return ctx.Err()
	}

	return nil
}

func addForeground(d int64) {
	mu.Lock()
	defer mu.Unlock()

	if fg == 0 && d > 0 {
		idle = make(chan struct{})
	}

	fg += d

	if fg == 0 {
		close(idle)
	}
}

func cpus() int64 {
	if n := procs.Load(); n > 0 {
		return n
	}

	return int64(runtime.GOMAXPROCS(0))
}

// Foreground is the number of requests in the foreground (metrics).
func Foreground() int64 {
	mu.Lock()
	defer mu.Unlock()

	return fg
}
