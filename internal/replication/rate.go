package replication

import (
	"sync"
	"time"
)

// RateWindow is the time over which a Meter gives its rates.
const RateWindow = 10 * time.Second

const rateSeconds = int64(RateWindow / time.Second)

// Meter counts the records and the bytes of a replication link, and gives
// their rates per second over the last RateWindow. It is safe for
// concurrent use.
type Meter struct {
	mu    sync.Mutex
	now   func() time.Time
	start time.Time
	slots [rateSeconds]rateSlot

	records uint64
	bytes   uint64
}

// rateSlot is the count of one second.
type rateSlot struct {
	sec     int64
	records int64
	bytes   int64
}

// NewMeter is a meter on the wall clock.
func NewMeter() *Meter {
	return newMeter(time.Now)
}

func newMeter(now func() time.Time) *Meter {
	return &Meter{now: now, start: now()}
}

// Add counts records and bytes now.
func (m *Meter) Add(records, bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sec := m.now().Unix()
	slot := &m.slots[sec%rateSeconds]

	if slot.sec != sec {
		*slot = rateSlot{sec: sec}
	}

	slot.records += records
	slot.bytes += bytes

	m.records += uint64(records)
	m.bytes += uint64(bytes)
}

// Rates are the records and the bytes per second over the last
// RateWindow (or since the start, for a younger meter).
func (m *Meter) Rates() (records, bytes float64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := m.now()
	first := now.Unix() - rateSeconds + 1

	var sumRecords, sumBytes int64

	for _, slot := range m.slots {
		if slot.sec >= first {
			sumRecords += slot.records
			sumBytes += slot.bytes
		}
	}

	from := time.Unix(first, 0)

	if m.start.After(from) {
		from = m.start
	}

	span := max(now.Sub(from).Seconds(), 1)

	return float64(sumRecords) / span, float64(sumBytes) / span
}

// Totals are the records and the bytes counted since the start.
func (m *Meter) Totals() (records, bytes uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.records, m.bytes
}
