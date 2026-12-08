package engine

import (
	"sync"
	"time"
)

// CompactStatus is the state of the compaction of one collection asked
// with StartCompact: the one that runs, or the last one that ended.
type CompactStatus struct {
	// Running: a compaction runs now. With false and no StartedAt, none was
	// asked since the collection opened.
	Running   bool       `json:"running"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`

	// Before is the segments when it started; After is the segments now
	// while it runs, and the result when it ended.
	Before CompactSize `json:"before"`
	After  CompactSize `json:"after"`

	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// compaction is the compaction asked with StartCompact, one at a time.
type compaction struct {
	mu     sync.Mutex
	status CompactStatus
	done   chan struct{}
}

// StartCompact starts Compact in the background and answers at once. When
// one runs already, it starts none: started is false and the status is of
// the one that runs. done is closed when that compaction ends.
func (c *Collection) StartCompact() (status CompactStatus, done <-chan struct{}, started bool, err error) {
	if err := c.enter(); err != nil {
		return CompactStatus{}, nil, false, err
	}

	if c.store() == nil {
		c.leave()

		return CompactStatus{}, nil, false, ErrNotSupported
	}

	before := c.segmentSize()

	c.leave()

	j := &c.compacting

	j.mu.Lock()
	defer j.mu.Unlock()

	if j.status.Running {
		return j.status, j.done, false, nil
	}

	now := time.Now().UTC()

	j.status = CompactStatus{Running: true, StartedAt: &now, Before: before, After: before}
	j.done = make(chan struct{})

	go c.runCompact(j, j.done, now)

	return j.status, j.done, true, nil
}

func (c *Collection) runCompact(j *compaction, done chan struct{}, began time.Time) {
	res, err := c.Compact()
	ended := time.Now().UTC()

	j.mu.Lock()

	j.status.Running = false
	j.status.EndedAt = &ended
	j.status.DurationMS = ended.Sub(began).Milliseconds()

	if err != nil {
		j.status.Error = err.Error()
	} else {
		j.status.Before, j.status.After = res.Before, res.After
	}

	j.mu.Unlock()

	close(done)
}

// CompactStatus is the compaction that runs, with the segments as they are
// now, or the last one that ended.
func (c *Collection) CompactStatus() CompactStatus {
	j := &c.compacting

	j.mu.Lock()
	st := j.status
	j.mu.Unlock()

	if !st.Running {
		return st
	}

	st.DurationMS = time.Since(*st.StartedAt).Milliseconds()

	if err := c.enter(); err == nil {
		if c.store() != nil {
			st.After = c.segmentSize()
		}

		c.leave()
	}

	return st
}
