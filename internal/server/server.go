// Package server serves the HTTP API of plan §12.1 on one or more listeners.
// Every data endpoint answers 503 until Attach gives it an open engine, so
// /health is only ok after recovery.
package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/thadeu/ndb/internal/engine"
	"github.com/thadeu/ndb/internal/locks"
	"github.com/thadeu/ndb/internal/logging"
	"github.com/thadeu/ndb/internal/streams"
)

// StatusClientClosed is the status for a request whose client went away
// before the answer (the nginx convention).
const StatusClientClosed = 499

type Server struct {
	db      atomic.Pointer[engine.DB]
	metrics metrics
	handler http.Handler
	http    *http.Server

	// heartbeat is the idle time of a watch stream before a heartbeat line.
	// stopCtx ends when Shutdown starts, so open watch streams do not hold it.
	heartbeat time.Duration
	stopCtx   context.Context

	// blobLimit is the largest blob in bytes (0 = DefaultBlobLimit).
	blobLimit int64

	// version is what /_stats reports; started is when New ran.
	version string
	started time.Time

	// tokens are the bearer tokens of the non-unix requests; none = open.
	tokens []Token

	// streams runs the /{s}/_streams routes of the default database, and
	// dbStreams the ones of the other databases (databases.go).
	streams   *streams.Service
	dbStreams dbStreams

	// log is the logger of the request lines (logs.go).
	log *logging.Logger

	// logSrc is where each log setting came from (settings.go).
	logSrc logSources

	// sec are the browser guards and the limits (guard.go, limit.go).
	// fails counts the failed token checks by IP; watches is the count of
	// open _watch streams.
	sec     Security
	fails   *failLimiter
	watches atomic.Int64

	// conns is the count of open client connections, on every listener.
	conns atomic.Int64

	// lanes limit the queries and the writes that run at once (work.go).
	lanes atomic.Pointer[lanes]

	// repl is the replication state (replication.go).
	repl replicationState
}

func New() *Server {
	stopCtx, stop := context.WithCancel(context.Background())
	s := &Server{heartbeat: defaultHeartbeat, stopCtx: stopCtx, started: time.Now()}
	s.log = logging.New(os.Stderr, logging.Options{Level: slog.LevelInfo, Format: logging.DefaultFormat, BodyMax: logging.DefaultBodyMax, SlowMs: logging.DefaultSlowMs})
	s.streams = streams.New(func() *engine.DB { return s.db.Load() })
	s.SetSecurity(DefaultSecurity())

	s.handler = s.observe(s.guard(s.authenticate(s.replicate(s.routes()))))
	s.http = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		ConnState:         s.trackConn,
	}

	s.http.RegisterOnShutdown(stop)

	return s
}

// SetToken makes every request that does not come in on the unix socket carry
// "Authorization: Bearer <token>", with every right. Call it before Serve.
// Empty = no token.
func (s *Server) SetToken(token string) {
	if token != "" {
		s.tokens = append(s.tokens, Token{Name: "token-file", Secret: token, Full: true})
	}
}

// SetTokens adds the scoped tokens of ndb.yml. With any token, a non-unix
// request must carry one. Call it before Serve.
func (s *Server) SetTokens(tokens []Token) {
	s.tokens = append(s.tokens, tokens...)
}

// SetVersion is the daemon version that GET /_stats reports.
func (s *Server) SetVersion(v string) {
	s.version = v
}

// Attach gives the server the open engine. Until then it is not ready.
func (s *Server) Attach(db *engine.DB) {
	s.db.Store(db)
}

func (s *Server) Handler() http.Handler {
	return s.handler
}

// trackConn counts the open client connections for ndb_open_connections.
// A request on an open connection is a state change that adds nothing.
func (s *Server) trackConn(_ net.Conn, state http.ConnState) {
	switch state {
	case http.StateNew:
		s.conns.Add(1)
	case http.StateClosed, http.StateHijacked:
		s.conns.Add(-1)
	}
}

// Serve answers on l until Shutdown. It returns nil after a Shutdown.
func (s *Server) Serve(l net.Listener) error {
	err := s.http.Serve(l)

	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}

// Shutdown stops the listeners and waits for the in-flight requests, until
// ctx ends.
// Shutdown stops the HTTP server, then closes the group stores of the
// streams (after the last request, so no group write is lost).
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.http.Shutdown(ctx)

	s.streams.Close()
	s.closeStreams("", true)

	return err
}

func (s *Server) routes() http.Handler {
	rt := &router{
		system: map[string][]route{
			"_health":         {{"GET", s.health}},
			"_metrics":        {{"GET", s.metricsPage}},
			"_collections":    {{"GET", s.ready(s.list)}},
			"_databases":      {{"GET", s.readyRoot(s.listDatabases)}},
			"_databases/{}":   {{"PUT", s.readyRoot(s.createDatabase)}, {"DELETE", s.readyRoot(s.dropDatabase)}},
			"_stats":          {{"GET", s.ready(s.globalStats)}},
			"_size":           {{"GET", s.ready(s.size)}},
			"_backup":         {{"POST", s.ready(s.backup)}},
			"_restore":        {{"POST", s.ready(s.restoreAny)}},
			"_pitr":           {{"GET", s.ready(s.pitrAll)}},
			"_blobs":          {{"POST", s.ready(s.putBlob)}},
			"_blobs/{}":       {{"GET", s.ready(s.getBlob)}},
			"_log":            {{"GET", s.getLog}, {"PUT", s.putLog}},
			"_cluster/{}":     {{"GET", s.readyRoot(s.getSettings)}, {"PUT", s.readyRoot(s.putSettings)}, {"POST", s.readyRoot(s.rotateKey)}},
			"_replication":    {{"GET", s.readyRoot(s.replicationStatus)}},
			"_replication/{}": {{"GET", s.ready(s.replicationGet)}, {"POST", s.readyRoot(s.replicationPost)}},
		},
		coll: map[string][]route{
			"": {
				{"PUT", s.ready(s.ensure)},
				{"GET", s.readyOr(s.getCollection, s.listPattern)},
				{"DELETE", s.ready(s.drop)},
			},
			"_truncate":        {{"POST", s.ready(s.truncate)}},
			"_indexes/{}":      {{"PUT", s.ready(s.ensureIndex)}, {"DELETE", s.ready(s.dropIndex)}},
			"_stats":           {{"GET", s.ready(s.stats)}},
			"_compact":         {{"POST", s.ready(s.compact)}, {"GET", s.ready(s.compactStatus)}},
			"_rename":          {{"POST", s.ready(s.rename)}},
			"_restore":         {{"POST", s.ready(s.restore)}},
			"_pitr":            {{"GET", s.ready(s.pitr)}},
			"_quarantine":      {{"GET", s.ready(s.quarantine)}},
			"_doc":             {{"POST", s.ready(s.writing(notOnStream(s.insertOne)))}},
			"_bulk":            {{"POST", s.ready(s.writing(notOnStream(s.bulk)))}},
			"_doc/{}":          {{"GET", s.ready(foreground(s.get))}, {"DELETE", s.ready(s.writing(s.removeID))}},
			"_update/{}":       {{"POST", s.ready(s.writing(notOnStream(s.updateID)))}},
			"_expire/{}":       {{"POST", s.ready(notOnStream(s.expire))}},
			"_persist/{}":      {{"POST", s.ready(notOnStream(s.persist))}},
			"_lock/{}":         {{"POST", s.ready(notOnStream(s.lock))}},
			"_unlock/{}":       {{"POST", s.ready(notOnStream(s.unlock))}},
			"_lock":            {{"POST", s.ready(notOnStream(s.lock))}},
			"_unlock":          {{"POST", s.ready(notOnStream(s.unlock))}},
			"_tx":              {{"POST", s.ready(s.writing(notOnStream(s.tx)))}},
			"_ttl/{}":          {{"GET", s.ready(s.ttl)}},
			"_search":          {{"POST", s.readyOr(s.reading(s.find), s.reading(s.findPattern))}},
			"_count":           {{"POST", s.readyOr(s.reading(s.countDocs), s.reading(s.countPattern))}},
			"_aggregate":       {{"POST", s.readyOr(s.reading(s.aggregate), s.reading(s.aggregatePattern))}},
			"_update_by_query": {{"POST", s.ready(s.writing(notOnStream(s.update)))}},
			"_delete_by_query": {{"POST", s.ready(s.writing(notOnStream(s.remove)))}},
			"_watch":           {{"POST", s.ready(s.watch)}},
			"_ack":             {{"POST", s.ready(s.ack)}},
		},
	}

	for key, routes := range streamRoutes(s) {
		rt.coll[key] = routes
	}

	return s.count(rt)
}

type handler func(http.ResponseWriter, *http.Request, *engine.DB)

// readyRoot gives fn the engine of the default database, whatever the
// database header says: the routes of the databases themselves.
func (s *Server) readyRoot(fn handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		db := s.db.Load()

		if db == nil {
			writeError(w, &apiError{status: http.StatusServiceUnavailable, code: "not_ready", msg: "ndb is recovering"})

			return
		}

		fn(w, r, db)
	}
}

// ready gives fn the engine of the database of the request (the
// Ndb-Database header, databases.go), or answers 503 while recovery runs. A
// collection pattern (logs-*) in the path is pattern_read_only.
func (s *Server) ready(fn handler) http.HandlerFunc {
	return s.readyOr(fn, nil)
}

// readyOr is ready, but a collection pattern in the path goes to many.
func (s *Server) readyOr(one, many handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		db := s.db.Load()

		if db == nil {
			writeError(w, &apiError{status: http.StatusServiceUnavailable, code: "not_ready", msg: "ndb is recovering"})

			return
		}

		db, r, err := s.database(r, db)
		if err != nil {
			writeError(w, err)

			return
		}

		fn := one

		// ?lock=<token>: the write of the holder of a lock (lock.go).
		if token := r.URL.Query().Get("lock"); token != "" {
			r = r.WithContext(locks.WithToken(r.Context(), token))
		}

		if engine.IsPattern(r.PathValue("coll")) {
			fn = many
		} else if s.partitioned(w, r, db) {
			return
		}

		if fn == nil {
			writeError(w, &apiError{status: http.StatusBadRequest, code: "pattern_read_only", msg: "a collection pattern only reads: find, aggregate, GET"})

			return
		}

		fn(w, r, db)
	}
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	if s.db.Load() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "recovering"})

		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
