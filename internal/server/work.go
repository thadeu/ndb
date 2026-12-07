package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/thadeu/ndb/internal/engine"
	"github.com/thadeu/ndb/internal/prio"
)

// Backpressure. A small server with many clients must not start every
// request at once: the CPU is shared by all of them, each one gets slower,
// the clients time out and retry, and the server does work no one waits
// for. So the queries (find, count, aggregate) and the writes run in two
// lanes with a fixed number of slots each (max_reads, max_writes; by
// default 4 and 16 per CPU). A request waits for a slot in its lane; past
// queue_wait it gets 503 overloaded with Retry-After, before any work. A
// client that goes away while it waits costs nothing, and a query that is
// running stops at its next check of the request context.
//
// A get by _id, the admin routes and _watch take no slot: they are cheap or
// have their own limit. Nor does a request of a lock holder (?lock=).
//
// Short queries first. Every request starts in the foreground (package
// prio). A query still working after prio.Budget rows (64 row groups) is
// a scan: it
// gives its reads slot back and waits for a slot of the scans lane
// (max_scans, 2 per CPU), and from then on it gives the CPU to the
// foreground requests at each row group. So on a small server a get by an
// index does not wait behind a scan of the whole collection, neither for a
// slot nor for the CPU. A scan already accepted is never shed: it waits for
// its slot as long as its client does.

// The defaults of the lanes.
const (
	readsPerCPU      = 4
	writesPerCPU     = 16
	scansPerCPU      = 2
	DefaultQueueWait = 10 * time.Second
)

// lane is one kind of work: its slots, and the counters of /_metrics.
type lane struct {
	name    string
	slots   chan struct{}
	waiting atomic.Int64
	shed    atomic.Int64
}

func newLane(name string, size, perCPU int) *lane {
	if size <= 0 {
		size = perCPU * runtime.GOMAXPROCS(0)
	}

	return &lane{name: name, slots: make(chan struct{}, size)}
}

// enter waits for a slot. It tells false when the wait ended without one:
// the client went away, or queue_wait passed (the answer is written).
func (s *Server) enter(l *lane, w http.ResponseWriter, r *http.Request) bool {
	select {
	case l.slots <- struct{}{}:
		return true
	default:
	}

	l.waiting.Add(1)
	defer l.waiting.Add(-1)

	timer := time.NewTimer(s.sec.QueueWait)
	defer timer.Stop()

	select {
	case l.slots <- struct{}{}:
		return true
	case <-r.Context().Done():
		writeError(w, &apiError{status: StatusClientClosed, code: "canceled", msg: "the client went away while the request waited for a slot"})

		return false
	case <-timer.C:
		l.shed.Add(1)

		w.Header().Set("Retry-After", strconv.Itoa(retryAfter(s.sec.QueueWait)))
		writeError(w, &apiError{status: http.StatusServiceUnavailable, code: "overloaded", msg: "every " + l.name + " slot was busy for " + s.sec.QueueWait.String() + "; retry later, or raise max_" + l.name})

		return false
	}
}

// take waits for a slot with no time limit: the request was accepted and
// only its client ends the wait.
func (l *lane) take(ctx context.Context) error {
	select {
	case l.slots <- struct{}{}:
		return nil
	default:
	}

	l.waiting.Add(1)
	defer l.waiting.Add(-1)

	select {
	case l.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// retryAfter is the Retry-After of a shed request, in seconds: a part of
// the wait, so the clients do not all come back at once.
func retryAfter(wait time.Duration) int {
	return max(1, int(wait.Seconds()/4))
}

// lanes are the lanes, made by SetSecurity (the routes are built before it
// runs, so they read the lanes at each request).
type lanes struct {
	reads, writes, scans *lane
}

func newLanes(sec Security) *lanes {
	return &lanes{
		reads:  newLane("reads", sec.MaxReads, readsPerCPU),
		writes: newLane("writes", sec.MaxWrites, writesPerCPU),
		scans:  newLane("scans", sec.MaxScans, scansPerCPU),
	}
}

// work runs fn in the lane that pick gives. With no lanes (a server
// without SetSecurity) fn runs at once.
func (s *Server) work(pick func(*lanes) *lane, fn handler) handler {
	if fn == nil {
		return nil
	}

	return func(w http.ResponseWriter, r *http.Request, db *engine.DB) {
		ls := s.lanes.Load()

		// The write of a lock holder takes no slot: the writes that wait for
		// its lock may hold every slot, and only the holder ends the wait.
		if ls == nil || r.URL.Query().Get("lock") != "" {
			foreground(fn)(w, r, db)

			return
		}

		held := pick(ls)

		if !s.enter(held, w, r) {
			return
		}

		// A query moves to the scans lane when it is demoted. A write keeps
		// its slot: it is demoted only for the CPU.
		var demote func(context.Context) error

		if held == ls.reads {
			demote = func(ctx context.Context) error {
				<-held.slots
				held = nil

				if err := ls.scans.take(ctx); err != nil {
					return err
				}

				held = ls.scans

				return nil
			}
		}

		ctx, end := prio.Start(r.Context(), demote)

		defer func() {
			end()

			if held != nil {
				<-held.slots
			}
		}()

		fn(w, r.WithContext(ctx), db)
	}
}

// foreground runs fn as a foreground request with no lane (a get by _id):
// the scans give it the CPU.
func foreground(fn handler) handler {
	if fn == nil {
		return nil
	}

	return func(w http.ResponseWriter, r *http.Request, db *engine.DB) {
		ctx, end := prio.Start(r.Context(), nil)
		defer end()

		fn(w, r.WithContext(ctx), db)
	}
}

// reading and writing put fn in the lane of the queries or of the writes.
func (s *Server) reading(fn handler) handler {
	return s.work(func(ls *lanes) *lane { return ls.reads }, fn)
}

func (s *Server) writing(fn handler) handler {
	return s.work(func(ls *lanes) *lane { return ls.writes }, fn)
}

// writeLaneMetrics prints the slots, the waiting requests and the shed ones
// of each lane.
func (s *Server) writeLaneMetrics(w io.Writer) {
	ls := s.lanes.Load()

	if ls == nil {
		return
	}

	lanes := []*lane{ls.reads, ls.writes, ls.scans}
	gauges := []struct {
		name, kind string
		value      func(l *lane) int64
	}{
		{"ndb_work_slots", "gauge", func(l *lane) int64 { return int64(cap(l.slots)) }},
		{"ndb_work_busy", "gauge", func(l *lane) int64 { return int64(len(l.slots)) }},
		{"ndb_work_waiting", "gauge", func(l *lane) int64 { return l.waiting.Load() }},
		{"ndb_work_shed_total", "counter", func(l *lane) int64 { return l.shed.Load() }},
	}

	for _, g := range gauges {
		fmt.Fprintf(w, "# TYPE %s %s\n", g.name, g.kind)

		for _, l := range lanes {
			fmt.Fprintf(w, "%s{lane=%q} %d\n", g.name, l.name, g.value(l))
		}
	}

	fmt.Fprintf(w, "# TYPE ndb_work_foreground gauge\nndb_work_foreground %d\n", prio.Foreground())
}
