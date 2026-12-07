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
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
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

	limitOnce.Do(func() {
		limit = cpuLimit("/sys/fs/cgroup/cpu.max", "/sys/fs/cgroup/cpu/cpu.cfs_quota_us", "/sys/fs/cgroup/cpu/cpu.cfs_period_us")
	})

	return cpusOf(runtime.GOMAXPROCS(0), limit)
}

// limit is the CPU quota of the cgroup of the daemon, read once.
var (
	limitOnce sync.Once
	limit     float64
)

// cpusOf is the CPUs the tasks share: GOMAXPROCS, or the cgroup quota
// rounded up when it is lower. Go keeps GOMAXPROCS at 2 or more in a
// container of 1 CPU, where 1 foreground task already holds the only CPU.
func cpusOf(procs int, limit float64) int64 {
	n := int64(procs)

	if limit > 0 {
		n = min(n, max(int64(math.Ceil(limit)), 1))
	}

	return n
}

// cpuLimit reads the CPU quota of a cgroup v2 (cpu.max) or v1 (quota and
// period): 1.5 is one and a half CPU, 0 no limit.
func cpuLimit(v2, v1Quota, v1Period string) float64 {
	if b, err := os.ReadFile(v2); err == nil {
		f := strings.Fields(string(b))

		if len(f) == 2 && f[0] != "max" {
			return ratio(f[0], f[1])
		}

		return 0
	}

	q, err1 := os.ReadFile(v1Quota)
	p, err2 := os.ReadFile(v1Period)

	if err1 != nil || err2 != nil {
		return 0
	}

	return ratio(strings.TrimSpace(string(q)), strings.TrimSpace(string(p)))
}

func ratio(quota, period string) float64 {
	q, err1 := strconv.ParseFloat(quota, 64)
	p, err2 := strconv.ParseFloat(period, 64)

	if err1 != nil || err2 != nil || q <= 0 || p <= 0 {
		return 0
	}

	return q / p
}

// CPUs is the CPUs the requests share: GOMAXPROCS, or the CPU quota of the
// cgroup when it is lower.
func CPUs() int64 {
	return cpus()
}

// Foreground is the number of requests in the foreground (metrics).
func Foreground() int64 {
	mu.Lock()
	defer mu.Unlock()

	return fg
}
