package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/engine"
)

// laneServer has one read slot and a short queue wait.
func laneServer(wait time.Duration) *Server {
	s := &Server{}
	s.SetSecurity(Security{MaxReads: 1, MaxWrites: 1, QueueWait: wait})

	return s
}

func TestWorkShedsARequestThatWaitsTooLong(t *testing.T) {
	s := laneServer(50 * time.Millisecond)
	release := make(chan struct{})
	started := make(chan struct{})

	var ran atomic.Int64

	slow := s.reading(func(w http.ResponseWriter, _ *http.Request, _ *engine.DB) {
		ran.Add(1)
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	})

	go slow(httptest.NewRecorder(), httptest.NewRequest("POST", "/c/_search", nil), nil)

	<-started

	rec := httptest.NewRecorder()
	began := time.Now()

	slow(rec, httptest.NewRequest("POST", "/c/_search", nil), nil)

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "overloaded") {
		t.Fatalf("got %d %s, want 503 overloaded", rec.Code, rec.Body)
	}

	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}

	if took := time.Since(began); took < 50*time.Millisecond || took > time.Second {
		t.Fatalf("shed after %v", took)
	}

	if ran.Load() != 1 {
		t.Fatalf("the shed request ran")
	}

	if s.lanes.Load().reads.shed.Load() != 1 {
		t.Fatal("shed not counted")
	}

	close(release)
}

func TestWorkLanesAreApart(t *testing.T) {
	s := laneServer(time.Second)
	release := make(chan struct{})
	started := make(chan struct{})

	read := s.reading(func(w http.ResponseWriter, _ *http.Request, _ *engine.DB) {
		close(started)
		<-release
	})

	go read(httptest.NewRecorder(), httptest.NewRequest("POST", "/c/_search", nil), nil)

	<-started

	rec := httptest.NewRecorder()

	s.writing(func(w http.ResponseWriter, _ *http.Request, _ *engine.DB) {
		w.WriteHeader(http.StatusCreated)
	})(rec, httptest.NewRequest("POST", "/c/_doc", nil), nil)

	if rec.Code != http.StatusCreated {
		t.Fatalf("a write waited for the read lane: %d", rec.Code)
	}

	close(release)
}

func TestWorkDropsAClientThatLeavesWhileItWaits(t *testing.T) {
	s := laneServer(time.Minute)
	release := make(chan struct{})
	started := make(chan struct{})

	var ran atomic.Int64

	h := s.reading(func(w http.ResponseWriter, _ *http.Request, _ *engine.DB) {
		if ran.Add(1) == 1 {
			close(started)
			<-release
		}
	})

	go h(httptest.NewRecorder(), httptest.NewRequest("POST", "/c/_search", nil), nil)

	<-started

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *httptest.ResponseRecorder)

	go func() {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("POST", "/c/_search", nil).WithContext(ctx), nil)
		done <- rec
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	rec := <-done

	if rec.Code != StatusClientClosed {
		t.Fatalf("got %d, want %d", rec.Code, StatusClientClosed)
	}

	close(release)

	if ran.Load() != 1 {
		t.Fatal("the request of a client that left ran")
	}

	if s.lanes.Load().reads.waiting.Load() != 0 {
		t.Fatal("waiting not given back")
	}
}

func TestWorkLetsALockHolderPass(t *testing.T) {
	s := laneServer(time.Minute)
	release := make(chan struct{})
	started := make(chan struct{})

	write := s.writing(func(w http.ResponseWriter, r *http.Request, _ *engine.DB) {
		if r.URL.Query().Get("lock") == "" {
			close(started)
			<-release
		}

		w.WriteHeader(http.StatusOK)
	})

	go write(httptest.NewRecorder(), httptest.NewRequest("POST", "/c/_update/a", nil), nil)

	<-started

	rec := httptest.NewRecorder()
	done := make(chan struct{})

	go func() {
		write(rec, httptest.NewRequest("POST", "/c/_update/a?lock=tok", nil), nil)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the write of the lock holder waited for a slot")
	}

	close(release)
}

func TestWorkWithoutSecurityRunsAtOnce(t *testing.T) {
	s := &Server{}
	rec := httptest.NewRecorder()

	s.reading(func(w http.ResponseWriter, _ *http.Request, _ *engine.DB) {
		w.WriteHeader(http.StatusTeapot)
	})(rec, httptest.NewRequest("POST", "/c/_search", nil), nil)

	if rec.Code != http.StatusTeapot {
		t.Fatalf("got %d", rec.Code)
	}
}
