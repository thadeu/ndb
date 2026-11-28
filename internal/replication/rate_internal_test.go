package replication

import (
	"testing"
	"time"
)

func TestMeterRateOverTheWindow(t *testing.T) {
	now := time.Unix(1000, 0)
	m := newMeter(func() time.Time { return now })

	records, bytes := m.Rates()

	if records != 0 || bytes != 0 {
		t.Fatalf("an empty meter has rates %g, %g", records, bytes)
	}

	for range 10 {
		m.Add(5, 500)

		now = now.Add(time.Second)
	}

	records, bytes = m.Rates()

	if records != 5 || bytes != 500 {
		t.Fatalf("rates = %g, %g, want 5, 500", records, bytes)
	}

	now = now.Add(RateWindow)

	records, bytes = m.Rates()

	if records != 0 || bytes != 0 {
		t.Fatalf("rates after a silent window = %g, %g", records, bytes)
	}

	gotRecords, gotBytes := m.Totals()

	if gotRecords != 50 || gotBytes != 5000 {
		t.Fatalf("totals = %d, %d", gotRecords, gotBytes)
	}
}

func TestMeterRateOfAYoungLink(t *testing.T) {
	now := time.Unix(1000, 0)
	m := newMeter(func() time.Time { return now })

	m.Add(10, 100)

	now = now.Add(2 * time.Second)

	records, bytes := m.Rates()

	if records != 5 || bytes != 50 {
		t.Fatalf("rates = %g, %g, want 5, 50 (2 s old)", records, bytes)
	}
}

func TestMeterUsesTheWallClock(t *testing.T) {
	m := NewMeter()

	m.Add(1, 10)

	records, _ := m.Rates()

	if records <= 0 {
		t.Fatalf("rate = %g", records)
	}
}
