package server

import (
	"fmt"
	"io"
	"net/http"
	"sort"
	"sync/atomic"

	"github.com/thadeu/ndb/internal/engine"
	ndbmetrics "github.com/thadeu/ndb/internal/metrics"
	"github.com/thadeu/ndb/internal/replication"
	"github.com/thadeu/ndb/internal/segment"
	"github.com/thadeu/ndb/internal/streams"
)

// metrics are plain counters, exported in the Prometheus text format.
type metrics struct {
	requests atomic.Int64
	errors   atomic.Int64
	canceled atomic.Int64
	rows     atomic.Int64
	writes   atomic.Int64

	// find and aggregate are the query latency by type.
	find      ndbmetrics.Histogram
	aggregate ndbmetrics.Histogram
}

// count wraps every route: it counts requests, errors and canceled queries.
func (s *Server) count(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := s.serveCounted(next, w, r)

		s.metrics.requests.Add(1)

		switch {
		case status == StatusClientClosed:
			s.metrics.canceled.Add(1)
		case status >= 400:
			s.metrics.errors.Add(1)
		}
	})
}

// serveCounted runs next and gives the status. Under observe the reqLog
// has it, so no second wrapper is made.
func (s *Server) serveCounted(next http.Handler, w http.ResponseWriter, r *http.Request) int {
	if rl, ok := w.(*reqLog); ok {
		next.ServeHTTP(rl, r)

		return rl.status
	}

	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}

	next.ServeHTTP(sw, r)

	return sw.status
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the real writer (flush, deadlines).
func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (s *Server) metricsPage(w http.ResponseWriter, _ *http.Request) {
	var ready, collections int

	db := s.db.Load()

	if db != nil {
		ready = 1
		collections = len(db.Definitions())
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4")

	fmt.Fprintf(w, "# TYPE ndb_requests_total counter\nndb_requests_total %d\n", s.metrics.requests.Load())
	fmt.Fprintf(w, "# TYPE ndb_request_errors_total counter\nndb_request_errors_total %d\n", s.metrics.errors.Load())
	fmt.Fprintf(w, "# TYPE ndb_requests_canceled_total counter\nndb_requests_canceled_total %d\n", s.metrics.canceled.Load())
	fmt.Fprintf(w, "# TYPE ndb_rows_returned_total counter\nndb_rows_returned_total %d\n", s.metrics.rows.Load())
	fmt.Fprintf(w, "# TYPE ndb_writes_total counter\nndb_writes_total %d\n", s.metrics.writes.Load())
	fmt.Fprintf(w, "# TYPE ndb_collections gauge\nndb_collections %d\n", collections)
	fmt.Fprintf(w, "# TYPE ndb_ready gauge\nndb_ready %d\n", ready)
	fmt.Fprintf(w, "# TYPE ndb_watch_streams gauge\nndb_watch_streams %d\n", s.watches.Load())
	fmt.Fprintf(w, "# TYPE ndb_column_cache_bytes gauge\nndb_column_cache_bytes %d\n", segment.ColumnCacheUsed())
	fmt.Fprintf(w, "# TYPE ndb_open_connections gauge\nndb_open_connections %d\n", s.conns.Load())

	ndbmetrics.WriteProcess(w)

	fmt.Fprint(w, "# TYPE ndb_query_seconds histogram\n")
	s.metrics.find.Write(w, "ndb_query_seconds", `type="find"`)
	s.metrics.aggregate.Write(w, "ndb_query_seconds", `type="aggregate"`)

	if db != nil {
		writeEngineMetrics(w, db)
	}

	writeStreamMetrics(w, s.streams.Metrics())
	s.writeReplicationMetrics(w)
	s.writeLaneMetrics(w)
}

// replicationStates are the values of ndb_replication_state.
var replicationStates = []string{replication.StateStarting, replication.StateStreaming, replication.StateResync, replication.StateDown}

// writeReplicationMetrics prints the lag and the state of each copy.
func (s *Server) writeReplicationMetrics(w io.Writer) {
	s.repl.mu.RLock()

	names := make([]string, 0, len(s.repl.copies))

	for name := range s.repl.copies {
		names = append(names, name)
	}

	s.repl.mu.RUnlock()

	sort.Strings(names)

	var copies []*replication.Copy

	for _, name := range names {
		if c := s.copyOf(name); c != nil {
			copies = append(copies, c)
		}
	}

	if len(copies) == 0 {
		return
	}

	fmt.Fprint(w, "# TYPE ndb_replication_lag_seconds gauge\n")

	for _, c := range copies {
		fmt.Fprintf(w, "ndb_replication_lag_seconds{database=%q} %g\n", c.Source().Local, c.Status().LagSeconds)
	}

	fmt.Fprint(w, "# TYPE ndb_replication_lag_records gauge\n")

	for _, c := range copies {
		fmt.Fprintf(w, "ndb_replication_lag_records{database=%q} %d\n", c.Source().Local, c.Status().LagRecords)
	}

	fmt.Fprint(w, "# TYPE ndb_replication_state gauge\n")

	for _, c := range copies {
		state := c.Status().State

		for _, st := range replicationStates {
			v := 0

			if st == state {
				v = 1
			}

			fmt.Fprintf(w, "ndb_replication_state{database=%q,state=%q} %d\n", c.Source().Local, st, v)
		}
	}

	writeReplicationTraffic(w, copies)
}

// writeReplicationTraffic prints the round trip to the owner and the
// records and bytes of the stream lines that each copy read.
func writeReplicationTraffic(w io.Writer, copies []*replication.Copy) {
	fmt.Fprint(w, "# TYPE ndb_replication_rtt_seconds gauge\n")

	for _, c := range copies {
		if ms := c.Status().RTTMs; ms > 0 {
			fmt.Fprintf(w, "ndb_replication_rtt_seconds{database=%q} %g\n", c.Source().Local, ms/1000)
		}
	}

	fmt.Fprint(w, "# TYPE ndb_replication_records_total counter\n")

	for _, c := range copies {
		records, _ := c.Traffic()

		fmt.Fprintf(w, "ndb_replication_records_total{database=%q} %d\n", c.Source().Local, records)
	}

	fmt.Fprint(w, "# TYPE ndb_replication_bytes_total counter\n")

	for _, c := range copies {
		_, bytes := c.Traffic()

		fmt.Fprintf(w, "ndb_replication_bytes_total{database=%q} %d\n", c.Source().Local, bytes)
	}
}

// writeStreamMetrics prints the series of the streams used since the start.
func writeStreamMetrics(w io.Writer, all []streams.StreamMetrics) {
	if len(all) == 0 {
		return
	}

	fmt.Fprint(w, "# TYPE ndb_stream_entries_added_total counter\n")

	for _, m := range all {
		fmt.Fprintf(w, "ndb_stream_entries_added_total{stream=%q} %d\n", m.Name, m.Added)
	}

	fmt.Fprint(w, "# TYPE ndb_stream_group_pending gauge\n")

	for _, m := range all {
		for _, g := range m.Groups {
			fmt.Fprintf(w, "ndb_stream_group_pending{stream=%q,group=%q} %d\n", m.Name, g.Name, g.Pending)
		}
	}

	fmt.Fprint(w, "# TYPE ndb_stream_group_waiting gauge\n")

	for _, m := range all {
		for _, g := range m.Groups {
			fmt.Fprintf(w, "ndb_stream_group_waiting{stream=%q,group=%q} %d\n", m.Name, g.Name, g.Waiting)
		}
	}

	fmt.Fprint(w, "# TYPE ndb_stream_group_lag gauge\n")

	for _, m := range all {
		for _, g := range m.Groups {
			if g.Lag != nil {
				fmt.Fprintf(w, "ndb_stream_group_lag{stream=%q,group=%q} %d\n", m.Name, g.Name, *g.Lag)
			}
		}
	}
}

// writeEngineMetrics prints the per-collection series and the blob store. They
// are read at scrape time, so the hot paths only pay for atomics.
func writeEngineMetrics(w io.Writer, db *engine.DB) {
	stats := db.AllStats()

	series := []struct {
		name, kind string
		value      func(engine.Stats) int64
	}{
		{"ndb_memtable_bytes", "gauge", func(s engine.Stats) int64 { return s.MemBytes }},
		{"ndb_segments", "gauge", func(s engine.Stats) int64 { return int64(s.Segments) }},
		{"ndb_tailer_lag_bytes", "gauge", func(s engine.Stats) int64 { return s.TailerLag }},
		{"ndb_quarantined_total", "counter", func(s engine.Stats) int64 { return s.Quarantined }},
		{"ndb_watch_subscribers", "gauge", func(s engine.Stats) int64 { return int64(s.Subscribers) }},
	}

	for _, m := range series {
		fmt.Fprintf(w, "# TYPE %s %s\n", m.name, m.kind)

		for _, st := range stats {
			fmt.Fprintf(w, "%s{collection=%q} %d\n", m.name, st.Name, m.value(st))
		}
	}

	fmt.Fprint(w, "# TYPE ndb_index_build_progress gauge\n")

	for _, st := range stats {
		for _, ix := range st.Indexes {
			fmt.Fprintf(w, "ndb_index_build_progress{collection=%q,field=%q} %g\n", st.Name, ix.Field, indexProgress(ix.State, ix.Done, ix.Total))
		}
	}

	writeWriterMetrics(w, stats)

	count, bytes := db.Blobs().Stats()

	fmt.Fprintf(w, "# TYPE ndb_blob_store_blobs gauge\nndb_blob_store_blobs %d\n", count)
	fmt.Fprintf(w, "# TYPE ndb_blob_store_bytes gauge\nndb_blob_store_bytes %d\n", bytes)
}

func writeWriterMetrics(w io.Writer, stats []engine.Stats) {
	fmt.Fprint(w, "# TYPE ndb_wal_records_total counter\n")

	for _, st := range stats {
		if st.Writer != nil {
			fmt.Fprintf(w, "ndb_wal_records_total{collection=%q} %d\n", st.Name, st.Writer.Records.Load())
		}
	}

	fmt.Fprint(w, "# TYPE ndb_commit_seconds histogram\n")

	for _, st := range stats {
		if st.Writer != nil {
			st.Writer.Commit.Write(w, "ndb_commit_seconds", fmt.Sprintf("collection=%q", st.Name))
		}
	}

	fmt.Fprint(w, "# TYPE ndb_write_wait_seconds histogram\n")

	for _, st := range stats {
		if st.Writer != nil {
			st.Writer.Wait.Write(w, "ndb_write_wait_seconds", fmt.Sprintf("collection=%q", st.Name))
		}
	}

	fmt.Fprint(w, "# TYPE ndb_fsync_seconds histogram\n")

	for _, st := range stats {
		if st.Writer != nil {
			st.Writer.Fsync.Write(w, "ndb_fsync_seconds", fmt.Sprintf("collection=%q", st.Name))
		}
	}
}

// indexProgress is 0..1: a ready index is 1.
func indexProgress(state string, done, total int) float64 {
	if state == "ready" || total == 0 {
		return 1
	}

	return float64(done) / float64(total)
}
