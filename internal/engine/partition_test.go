package engine_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/catalog"
)

func TestPartitionSweepAndRestart(t *testing.T) {
	dir := t.TempDir()
	db := open(t, cfg(dir, nil))

	def, err := db.EnsurePartitioned(catalog.Def{Name: "logs", Time: "ts", PartitionBy: "day", Retention: "2d"})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)

	for _, at := range []time.Time{now.AddDate(0, 0, -10), now.AddDate(0, 0, -1), now} {
		col, err := db.PartitionAt(def, at)
		if err != nil {
			t.Fatal(err)
		}

		if _, err := col.Insert(ctx, []byte(`{"ts":"`+at.Format(time.RFC3339)+`"}`)); err != nil {
			t.Fatal(err)
		}
	}

	if got := db.Partitions(def, true, now); !slices.Equal(got, []string{"logs-2026-11-06", "logs-2026-11-07"}) {
		t.Fatalf("live = %v", got)
	}

	dropped, err := db.SweepPartitions(now)
	if err != nil || !slices.Equal(dropped, []string{"logs-2026-10-28"}) {
		t.Fatalf("sweep = %v, %v", dropped, err)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// The logical collection and its partitions come back after a restart.
	db = open(t, cfg(dir, nil))

	if got := db.Partitions(def, false, now); !slices.Equal(got, []string{"logs-2026-11-06", "logs-2026-11-07"}) {
		t.Fatalf("after restart = %v", got)
	}

	if _, ok := db.Partitioned("logs"); !ok {
		t.Fatal("the logical definition is gone")
	}
}

// "6mo" is six calendar months after the end of the period, and
// keep_partitions keeps the newest partitions and drops the others.
func TestPartitionSweepByMonthsAndByCount(t *testing.T) {
	cases := []struct {
		name string
		def  catalog.Def
		live []string
	}{
		{"retention 6mo", catalog.Def{Name: "calls", Time: "ts", PartitionBy: "month", Retention: "6mo"}, []string{"calls-2026-05", "calls-2026-06", "calls-2026-11"}},
		{"keep 2", catalog.Def{Name: "calls", Time: "ts", PartitionBy: "month", KeepPartitions: 2}, []string{"calls-2026-06", "calls-2026-11"}},
		{"ttl 6mo drops the partitions too", catalog.Def{Name: "calls", Time: "ts", PartitionBy: "month", TTL: "6mo"}, []string{"calls-2026-05", "calls-2026-06", "calls-2026-11"}},
		{"both: the shorter one wins", catalog.Def{Name: "calls", Time: "ts", PartitionBy: "month", Retention: "6mo", KeepPartitions: 1}, []string{"calls-2026-11"}},
	}

	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	months := []time.Time{now.AddDate(0, -8, 0), now.AddDate(0, -7, 0), now.AddDate(0, -6, 0), now.AddDate(0, -5, 0), now}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := open(t, cfg(t.TempDir(), nil))

			def, err := db.EnsurePartitioned(tc.def)
			if err != nil {
				t.Fatal(err)
			}

			for _, at := range months {
				if _, err := db.PartitionAt(def, at); err != nil {
					t.Fatal(err)
				}
			}

			if got := db.Partitions(def, true, now); !slices.Equal(got, tc.live) {
				t.Fatalf("live = %v, want %v", got, tc.live)
			}

			if _, err := db.SweepPartitions(now); err != nil {
				t.Fatal(err)
			}

			if got := db.Partitions(def, false, now); !slices.Equal(got, tc.live) {
				t.Fatalf("after the sweep = %v, want %v", got, tc.live)
			}
		})
	}
}

// keep_partitions picks the newest by the time of the period, not by the
// text of the name: of the days 1, 3, 5 and 10, keep 1 keeps the 10th and
// drops 1, 3 and 5 (a text order of 1, 10, 3, 5 would keep the 5th).
func TestKeepPartitionsKeepsTheNewestByTime(t *testing.T) {
	db := open(t, cfg(t.TempDir(), nil))

	def, err := db.EnsurePartitioned(catalog.Def{Name: "logs", Time: "ts", PartitionBy: "day", KeepPartitions: 1})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

	for _, ago := range []int{1, 3, 5, 10} {
		if _, err := db.PartitionAt(def, now.AddDate(0, 0, -ago)); err != nil {
			t.Fatal(err)
		}
	}

	// The days are 2026-11-09, -07, -05 and 2026-10-31: the newest is the 9th.
	dropped, err := db.SweepPartitions(now)
	if err != nil || !slices.Equal(dropped, []string{"logs-2026-10-31", "logs-2026-11-05", "logs-2026-11-07"}) {
		t.Fatalf("sweep = %v, %v", dropped, err)
	}

	if got := db.Partitions(def, false, now); !slices.Equal(got, []string{"logs-2026-11-09"}) {
		t.Fatalf("kept = %v", got)
	}

	for _, day := range []int{1, 3, 5, 10} {
		if _, err := db.PartitionAt(def, time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}

	dropped, err = db.SweepPartitions(now)
	if err != nil || len(dropped) != 4 || slices.Contains(dropped, "logs-2026-12-10") {
		t.Fatalf("second sweep = %v, %v", dropped, err)
	}

	if got := db.Partitions(def, false, now); !slices.Equal(got, []string{"logs-2026-12-10"}) {
		t.Fatalf("kept = %v, want the 10th", got)
	}
}

// In a list of collections, the name of a partitioned collection reads its
// live partitions; the caller picks the list, ndb does not choose from the
// query.
func TestMatchAListWithAPartitionedName(t *testing.T) {
	db := open(t, cfg(t.TempDir(), nil))

	def, err := db.EnsurePartitioned(catalog.Def{Name: "logs", Time: "ts", PartitionBy: "day"})
	if err != nil {
		t.Fatal(err)
	}

	today := time.Now().UTC()

	for _, at := range []time.Time{today.AddDate(0, 0, -1), today} {
		if _, err := db.PartitionAt(def, at); err != nil {
			t.Fatal(err)
		}
	}

	ensure(t, db, catalog.Def{Name: "other"})

	names, err := db.Match("other,logs,logs-*")
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"logs-" + today.AddDate(0, 0, -1).Format(time.DateOnly), "logs-" + today.Format(time.DateOnly), "other"}

	if !slices.Equal(names, want) {
		t.Fatalf("Match = %v, want %v", names, want)
	}

	if _, err := db.Match("other,nope"); !errors.Is(err, catalog.ErrUnknown) {
		t.Fatalf("an unknown name: %v", err)
	}
}
