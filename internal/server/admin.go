package server

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/diskusage"
	"github.com/thadeu/ndb/internal/engine"
)

const (
	defaultQuarantineLimit = 100
	maxQuarantineLimit     = 1000

	// quarantineLineMax is how much of a bad line the API returns. The
	// tailer keeps the first 4 KiB.
	quarantineLineMax = 2048
)

// partBytes is the disk usage of one collection by part.
type partBytes struct {
	WAL      int64 `json:"wal"`
	Segments int64 `json:"segments"`
	Meta     int64 `json:"meta"`
}

// statsBody is the answer of GET /{coll}/_stats and one element of
// GET /_stats.
type statsBody struct {
	Name        string            `json:"name"`
	Write       catalog.WriteMode `json:"write"`
	Rows        int               `json:"rows"`
	Quarantined int64             `json:"quarantined"`
	Indexes     []indexBody       `json:"indexes"`
	Encrypting  []indexBody       `json:"encrypting,omitempty"`
	Segments    int               `json:"segments"`
	WALFiles    int               `json:"wal_files"`
	Bytes       partBytes         `json:"bytes"`
	Total       int64             `json:"total"`
	Asleep      bool              `json:"asleep"`
}

func collectionStats(st engine.Stats, du diskusage.Collection) statsBody {
	return statsBody{
		Name:        st.Name,
		Write:       st.Write,
		Rows:        st.Rows,
		Quarantined: st.Quarantined,
		Indexes:     indexBodies(st),
		Encrypting:  infoBodies(st.Encrypting),
		Segments:    du.SegmentFiles,
		WALFiles:    du.WALFiles,
		Bytes:       partBytes{WAL: du.Bytes.WAL, Segments: du.Bytes.Segments, Meta: du.Bytes.Meta},
		Total:       du.Total,
		Asleep:      st.Asleep,
	}
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	col, err := db.Get(r.PathValue("coll"))
	if err != nil {
		writeError(w, err)

		return
	}

	st := col.Stats()
	du := diskusage.ScanCollection(col.Dir(), st.Name)

	writeJSON(w, http.StatusOK, collectionStats(st, du))
}

// globalStats is GET /_stats: every collection plus totals, the shared
// files and the daemon identity.
func (s *Server) globalStats(w http.ResponseWriter, _ *http.Request, db *engine.DB) {
	cols := []statsBody{}

	var totals struct {
		Collections int   `json:"collections"`
		Asleep      int   `json:"asleep"`
		Rows        int   `json:"rows"`
		Quarantined int64 `json:"quarantined"`
		Segments    int   `json:"segments"`
		WALFiles    int   `json:"wal_files"`
		Bytes       int64 `json:"bytes"`
	}

	for _, st := range db.AllStats() {
		col, err := db.Get(st.Name)
		if err != nil {
			continue
		}

		body := collectionStats(st, diskusage.ScanCollection(col.Dir(), st.Name))

		cols = append(cols, body)

		totals.Collections++

		if body.Asleep {
			totals.Asleep++
		}

		totals.Rows += body.Rows
		totals.Quarantined += body.Quarantined
		totals.Segments += body.Segments
		totals.WALFiles += body.WALFiles
		totals.Bytes += body.Total
	}

	shared := sharedUsage(db.Dir())

	totals.Bytes += shared.Total()

	writeJSON(w, http.StatusOK, map[string]any{
		"version":        s.version,
		"uptime_seconds": time.Since(s.started).Seconds(),
		"collections":    cols,
		"totals":         totals,
		"blobs_bytes":    shared.Blobs,
		"cursors_bytes":  shared.Cursors,
		"shared_bytes":   shared.Total(),
	})
}

// sharedUsage is the usage of the files that no collection owns: blobs,
// cursors and the catalog.
func sharedUsage(dataDir string) diskusage.Parts {
	u, err := diskusage.Scan(dataDir)
	if err != nil {
		return diskusage.Parts{}
	}

	return u.Shared
}

// size is GET /_size: the same disk scan as "ndb size".
func (s *Server) size(w http.ResponseWriter, _ *http.Request, db *engine.DB) {
	u, err := diskusage.Scan(db.Dir())
	if err != nil {
		writeError(w, err)

		return
	}

	if u.Collections == nil {
		u.Collections = []diskusage.Collection{}
	}

	writeJSON(w, http.StatusOK, u)
}

// getCollection is GET /{coll}: the catalog definition and the state of
// each index, in the shape of the PUT answer.
func (s *Server) getCollection(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	name := r.PathValue("coll")

	col, err := db.Get(name)
	if err != nil {
		writeError(w, err)

		return
	}

	def, ok := db.Definition(name)
	if !ok {
		writeError(w, catalog.ErrUnknown)

		return
	}

	writeJSON(w, http.StatusOK, collectionBody(def, col.Stats()))
}

// compact is POST /{coll}/_compact: seal, then merge every segment, in the
// background. It answers 202 at once with the state of the compaction; one
// that runs already is not started again. With ?wait=true it answers 200
// when the compaction ended, as a failed one answers its error.
func (s *Server) compact(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	name := r.PathValue("coll")

	col, err := db.Get(name)
	if err != nil {
		writeError(w, err)

		return
	}

	st, done, started, err := col.StartCompact()
	if err != nil {
		writeError(w, err)

		return
	}

	if started {
		go func() {
			<-done

			end := col.CompactStatus()

			if end.Error != "" {
				slog.Error("compaction failed", "collection", name, "err", end.Error, "ms", end.DurationMS)

				return
			}

			slog.Info("compaction done", "collection", name, "before", end.Before, "after", end.After, "ms", end.DurationMS)
		}()
	}

	if r.URL.Query().Get("wait") != "true" {
		writeJSON(w, http.StatusAccepted, compactBody(name, st))

		return
	}

	longPoll(w)

	select {
	case <-done:
	case <-r.Context().Done():
		return
	}

	end := col.CompactStatus()

	if end.Error != "" {
		writeError(w, &apiError{status: http.StatusInternalServerError, code: "compact_failed", msg: end.Error})

		return
	}

	writeJSON(w, http.StatusOK, compactBody(name, end))
}

// compactStatus is GET /{coll}/_compact: the compaction that runs, or the
// last one that ended since the collection opened.
func (s *Server) compactStatus(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	name := r.PathValue("coll")

	col, err := db.Get(name)
	if err != nil {
		writeError(w, err)

		return
	}

	writeJSON(w, http.StatusOK, compactBody(name, col.CompactStatus()))
}

func compactBody(name string, st engine.CompactStatus) map[string]any {
	out := map[string]any{
		"collection":  name,
		"running":     st.Running,
		"before":      st.Before,
		"after":       st.After,
		"duration_ms": st.DurationMS,
	}

	if st.StartedAt != nil {
		out["started_at"] = st.StartedAt
	}

	if st.EndedAt != nil {
		out["ended_at"] = st.EndedAt
	}

	if st.Error != "" {
		out["error"] = st.Error
	}

	return out
}

type quarantineBody struct {
	TS        string `json:"ts"`
	File      string `json:"file"`
	Offset    int64  `json:"offset"`
	Error     string `json:"error"`
	Line      string `json:"line"`
	Truncated bool   `json:"truncated,omitempty"`
}

// quarantine is GET /{coll}/_quarantine?limit=N: the last N bad lines of
// a direct collection (default 100, at most 1000), oldest first. An
// engine-mode collection has none.
func (s *Server) quarantine(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	name := r.PathValue("coll")

	limit, err := quarantineLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeError(w, err)

		return
	}

	col, err := db.Get(name)
	if err != nil {
		writeError(w, err)

		return
	}

	rows, total, err := col.Quarantine(limit)
	if err != nil {
		writeError(w, err)

		return
	}

	out := make([]quarantineBody, len(rows))

	for i, row := range rows {
		line, cut := cutLine(row.Line, quarantineLineMax)

		out[i] = quarantineBody{
			TS:        row.TS,
			File:      row.File,
			Offset:    row.Offset,
			Error:     row.Reason,
			Line:      line,
			Truncated: row.Truncated || cut,
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"collection": name, "total": total, "rows": out})
}

func quarantineLimit(raw string) (int, error) {
	if raw == "" {
		return defaultQuarantineLimit, nil
	}

	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		return 0, badRequest("limit must be a positive integer")
	}

	return min(n, maxQuarantineLimit), nil
}

// cutLine cuts s to at most max bytes, on a character boundary.
func cutLine(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}

	cut := max

	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut], true
}

// truncate is POST /{coll}/_truncate?confirm={coll}: remove every
// document, keep the definition and the indexes.
func (s *Server) truncate(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	name := r.PathValue("coll")

	// The hold keeps every stream request out until the group store is
	// gone: a request that opened it in between would keep the old groups.
	release := s.streamsFor(r).Hold(name)

	err := db.Truncate(name, r.URL.Query().Get("confirm"))

	release(err == nil && isStream(db, name))

	if err != nil {
		writeError(w, err)

		return
	}

	s.logInfo(w, r, "collection truncated")

	writeJSON(w, http.StatusOK, map[string]any{"collection": name, "truncated": true})
}

// drop is DELETE /{coll}?confirm={coll}: remove the collection, its
// definition and the positions of its watch consumers.
func (s *Server) drop(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	name := r.PathValue("coll")

	release := s.streamsFor(r).Hold(name)

	err := db.Drop(name, r.URL.Query().Get("confirm"))

	release(false)

	if err != nil {
		writeError(w, err)

		return
	}

	s.logInfo(w, r, "collection dropped")

	writeJSON(w, http.StatusOK, map[string]any{"collection": name, "dropped": true})
}

// rename is POST /{coll}/_rename {"to", "replace"}: the collection takes the
// new name; with replace, an existing target goes aside first.
func (s *Server) rename(w http.ResponseWriter, r *http.Request, db *engine.DB) {
	var req struct {
		To      string `json:"to"`
		Replace bool   `json:"replace"`
	}

	body, err := readBody(w, r, engine.DefaultMaxLine)
	if err == nil {
		err = decode(body, &req)
	}

	if err == nil && req.To == "" {
		err = badRequest("to is required")
	}

	if err == nil {
		err = s.mayAlso(r, req.To, accessAdmin)
	}

	name := r.PathValue("coll")

	if err == nil {
		release := s.streamsFor(r).Hold(name, req.To)

		err = db.Rename(name, req.To, req.Replace)

		release(false)
	}

	if err != nil {
		writeError(w, err)

		return
	}

	s.logInfo(w, r, "collection renamed", slog.String("to", req.To), slog.Bool("replace", req.Replace))

	writeJSON(w, http.StatusOK, map[string]any{"collection": req.To, "renamed_from": name, "replaced": req.Replace})
}
