package catalog_test

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thadeu/ndb/internal/catalog"
)

func open(t *testing.T, opts catalog.Options) (*catalog.Catalog, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "catalog.bolt")

	c, err := catalog.Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { c.Close() })

	return c, path
}

func TestEnsureCreatesWithDefaults(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	def, err := c.Ensure(catalog.Def{Name: "posts"}, catalog.FromCode)
	if err != nil {
		t.Fatal(err)
	}

	if def.Write != catalog.Engine || def.Durability != catalog.Strict {
		t.Fatalf("defaults not applied: %+v", def)
	}
}

func TestPathWithoutWriteMeansDirect(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	def, err := c.Ensure(catalog.Def{Name: "calls", Path: "/data/*.ndjson"}, catalog.FromCode)
	if err != nil || def.Write != catalog.Direct {
		t.Fatalf("def=%+v err=%v", def, err)
	}
}

func TestEnsureIsIdempotent(t *testing.T) {
	c, _ := open(t, catalog.Options{})
	d := catalog.Def{Name: "posts", Indexes: []string{"status"}}

	a, err := c.Ensure(d, catalog.FromCode)
	if err != nil {
		t.Fatal(err)
	}

	b, err := c.Ensure(d, catalog.FromCode)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(a.Indexes, b.Indexes) {
		t.Fatalf("%+v != %+v", a, b)
	}
}

func TestIndexesAreMerged(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	c.Ensure(catalog.Def{Name: "calls", Indexes: []string{"status"}}, catalog.FromCode)

	def, err := c.Ensure(catalog.Def{Name: "calls", Indexes: []string{"dnis", "status"}}, catalog.FromYAML)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(def.Indexes, []string{"dnis", "status"}) {
		t.Fatalf("indexes = %v", def.Indexes)
	}
}

func TestConflicts(t *testing.T) {
	base := catalog.Def{Name: "calls", Time: "ts", Write: catalog.Direct, Path: "/data/*.ndjson"}

	changes := map[string]catalog.Def{
		"time":  {Name: "calls", Time: "created_at"},
		"write": {Name: "calls", Write: catalog.Engine},
		"path":  {Name: "calls", Path: "/other/*.ndjson"},
	}

	for field, change := range changes {
		t.Run(field, func(t *testing.T) {
			c, _ := open(t, catalog.Options{})

			if _, err := c.Ensure(base, catalog.FromCode); err != nil {
				t.Fatal(err)
			}

			if _, err := c.Ensure(change, catalog.FromCode); !errors.Is(err, catalog.ErrConflict) {
				t.Fatalf("want ErrConflict, got %v", err)
			}
		})
	}
}

func TestEmptyFieldMeansNotSpecified(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	c.Ensure(catalog.Def{Name: "calls", Time: "ts"}, catalog.FromYAML)

	def, err := c.Ensure(catalog.Def{Name: "calls", Indexes: []string{"x"}}, catalog.FromCode)
	if err != nil {
		t.Fatal(err)
	}

	if def.Time != "ts" {
		t.Fatalf("existing fields lost: %+v", def)
	}
}

func TestYAMLWinsOperatorSettings(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	c.Ensure(catalog.Def{Name: "logs", Durability: catalog.Relaxed, Retention: "30d"}, catalog.FromYAML)

	def, err := c.Ensure(catalog.Def{Name: "logs", Durability: catalog.Strict, Retention: "7d"}, catalog.FromCode)
	if err != nil {
		t.Fatal(err)
	}

	if def.Durability != catalog.Relaxed || def.Retention != "30d" {
		t.Fatalf("code overrode YAML: %+v", def)
	}

	def, _ = c.Ensure(catalog.Def{Name: "logs", Retention: "90d"}, catalog.FromYAML)

	if def.Retention != "90d" {
		t.Fatalf("YAML could not change its own setting: %+v", def)
	}
}

func TestCodeSetsOperatorSettingsWhenYAMLDidNot(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	c.Ensure(catalog.Def{Name: "logs"}, catalog.FromCode)

	def, _ := c.Ensure(catalog.Def{Name: "logs", Durability: catalog.Relaxed}, catalog.FromCode)

	if def.Durability != catalog.Relaxed {
		t.Fatalf("got %+v", def)
	}
}

func TestValidation(t *testing.T) {
	bad := map[string]catalog.Def{
		"empty name":         {Name: ""},
		"bad name":           {Name: "Posts!"},
		"direct needs path":  {Name: "a", Write: catalog.Direct},
		"engine has no path": {Name: "a", Write: catalog.Engine, Path: "/x/*.ndjson"},
		"bad write":          {Name: "a", Write: "both"},
		"bad durability":     {Name: "a", Durability: "maybe"},
		"empty index":        {Name: "a", Indexes: []string{""}},
		"line size too big":  {Name: "a", MaxLineSize: 17 << 20},
	}

	for name, def := range bad {
		t.Run(name, func(t *testing.T) {
			c, _ := open(t, catalog.Options{})

			if _, err := c.Ensure(def, catalog.FromCode); !errors.Is(err, catalog.ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
		})
	}
}

func TestImplicit(t *testing.T) {
	off, _ := open(t, catalog.Options{})

	if _, err := off.EnsureImplicit("posts"); !errors.Is(err, catalog.ErrUnknown) {
		t.Fatalf("implicit off: want ErrUnknown, got %v", err)
	}

	on, _ := open(t, catalog.Options{AllowImplicit: true})

	def, err := on.EnsureImplicit("posts")
	if err != nil {
		t.Fatalf("def=%+v err=%v", def, err)
	}

	on.Ensure(catalog.Def{Name: "calls"}, catalog.FromCode)

	def, _ = on.EnsureImplicit("calls")

	if def.Write != catalog.Engine {
		t.Fatalf("implicit changed an existing collection: %+v", def)
	}
}

func TestDropIndex(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	c.Ensure(catalog.Def{Name: "a", Indexes: []string{"x", "y"}}, catalog.FromCode)

	def, err := c.DropIndex("a", "x")
	if err != nil || !slices.Equal(def.Indexes, []string{"y"}) {
		t.Fatalf("def=%+v err=%v", def, err)
	}

	if _, err := c.DropIndex("missing", "x"); !errors.Is(err, catalog.ErrUnknown) {
		t.Fatalf("got %v", err)
	}
}

func TestPersistsAcrossReopen(t *testing.T) {
	c, path := open(t, catalog.Options{})

	c.Ensure(catalog.Def{Name: "posts", Indexes: []string{"status"}}, catalog.FromCode)
	c.Close()

	again, err := catalog.Open(path, catalog.Options{})
	if err != nil {
		t.Fatal(err)
	}

	defer again.Close()

	def, ok := again.Get("posts")

	if !ok || !slices.Equal(def.Indexes, []string{"status"}) {
		t.Fatalf("def=%+v ok=%v", def, ok)
	}

	if len(again.List()) != 1 {
		t.Fatalf("list = %v", again.List())
	}
}

func TestTTLNeedsTime(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	_, err := c.Ensure(catalog.Def{Name: "sessions", TTL: "24h"}, catalog.FromCode)
	if !errors.Is(err, catalog.ErrInvalid) {
		t.Fatalf("ttl without time: %v", err)
	}

	def, err := c.Ensure(catalog.Def{Name: "sessions", Time: "created_at", TTL: "1d"}, catalog.FromCode)
	if err != nil || def.TTL != "1d" {
		t.Fatalf("def=%+v err=%v", def, err)
	}
}

func TestTTLAndExpiresFieldExcludeEachOther(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	_, err := c.Ensure(catalog.Def{Name: "a", Time: "t", TTL: "1h", ExpiresField: "e"}, catalog.FromCode)
	if !errors.Is(err, catalog.ErrInvalid) {
		t.Fatalf("both set in one declaration: %v", err)
	}

	if _, err := c.Ensure(catalog.Def{Name: "b", Time: "t", TTL: "1h"}, catalog.FromCode); err != nil {
		t.Fatal(err)
	}

	_, err = c.Ensure(catalog.Def{Name: "b", ExpiresField: "e"}, catalog.FromCode)
	if !errors.Is(err, catalog.ErrInvalid) {
		t.Fatalf("both set after a merge: %v", err)
	}
}

func TestTTLChangeConflicts(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	if _, err := c.Ensure(catalog.Def{Name: "a", ExpiresField: "expires_at"}, catalog.FromCode); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Ensure(catalog.Def{Name: "a", ExpiresField: "expires_at"}, catalog.FromCode); err != nil {
		t.Fatalf("same value: %v", err)
	}

	if _, err := c.Ensure(catalog.Def{Name: "a", ExpiresField: "other"}, catalog.FromCode); !errors.Is(err, catalog.ErrConflict) {
		t.Fatalf("changed expires_field: %v", err)
	}

	if _, err := c.Ensure(catalog.Def{Name: "d", Time: "t", TTL: "1h"}, catalog.FromCode); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Ensure(catalog.Def{Name: "d", TTL: "2h"}, catalog.FromCode); !errors.Is(err, catalog.ErrConflict) {
		t.Fatalf("changed ttl: %v", err)
	}
}

func TestDurationsAreValidated(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	for _, d := range []catalog.Def{
		{Name: "a", Time: "t", TTL: "soon"},
		{Name: "b", Time: "t", TTL: "-1h"},
		{Name: "c", Retention: "forever"},
		{Name: "d", WALRetention: "-1h"},
		{Name: "e", Path: "/x/*.ndjson", WALRetention: "7d"},
	} {
		if _, err := c.Ensure(d, catalog.FromCode); !errors.Is(err, catalog.ErrInvalid) {
			t.Fatalf("%+v: %v", d, err)
		}
	}
}

func TestParseDuration(t *testing.T) {
	cases := map[string]time.Duration{
		"30d":    30 * 24 * time.Hour,
		"2w":     14 * 24 * time.Hour,
		"90m":    90 * time.Minute,
		"1h30m":  90 * time.Minute,
		"1500ms": 1500 * time.Millisecond,
	}

	for in, want := range cases {
		got, err := catalog.ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("%q: got %v err %v, want %v", in, got, err, want)
		}
	}

	for _, bad := range []string{"", "d", "0", "0s", "-5d", "x30d"} {
		if _, err := catalog.ParseDuration(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestCutoff(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"6mo": time.Date(2026, 5, 7, 12, 0, 0, 0, time.UTC),
		"1mo": time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC),
		"30d": now.AddDate(0, 0, -30),
		"2h":  now.Add(-2 * time.Hour),
	}

	for in, want := range cases {
		got, err := catalog.Cutoff(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q: got %v err %v, want %v", in, got, err, want)
		}
	}

	for _, bad := range []string{"mo", "0mo", "-1mo", "x6mo", "6 mo"} {
		if _, err := catalog.Cutoff(bad, now); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}

	if got, err := catalog.Expiry("6mo", now); err != nil || !got.Equal(time.Date(2027, 5, 7, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("expiry 6mo = %v, %v", got, err)
	}

	// Months are for ttl and retention only: other durations stay fixed lengths.
	if _, err := catalog.ParseDuration("6mo"); err == nil {
		t.Error("ParseDuration took 6mo")
	}
}

func TestRetentionInMonthsAndKeepPartitions(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	if _, err := c.Ensure(catalog.Def{Name: "calls", Time: "ts", PartitionBy: "month", Retention: "6mo", KeepPartitions: 6}, catalog.FromCode); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Ensure(catalog.Def{Name: "sessions", Time: "ts", TTL: "6mo"}, catalog.FromCode); err != nil {
		t.Fatal(err)
	}

	for _, d := range []catalog.Def{
		{Name: "a", Time: "ts", WALRetention: "6mo"},
		{Name: "b", Time: "ts", KeepPartitions: 3},
		{Name: "c", Time: "ts", PartitionBy: "month", KeepPartitions: -1},
	} {
		if _, err := c.Ensure(d, catalog.FromCode); !errors.Is(err, catalog.ErrInvalid) {
			t.Fatalf("%+v: %v", d, err)
		}
	}

	next, err := c.Ensure(catalog.Def{Name: "calls", KeepPartitions: 12}, catalog.FromCode)
	if err != nil || next.KeepPartitions != 12 || next.Retention != "6mo" {
		t.Fatalf("change keep_partitions: %+v, %v", next, err)
	}

	if part := catalog.PartitionDef(next, "calls-2026-11"); part.KeepPartitions != 0 {
		t.Fatalf("a partition has keep_partitions %d", part.KeepPartitions)
	}
}

func TestWALRetentionIsAnOperatorSetting(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	c.Ensure(catalog.Def{Name: "outbox", WALRetention: "7d"}, catalog.FromYAML)

	def, err := c.Ensure(catalog.Def{Name: "outbox", WALRetention: "1d"}, catalog.FromCode)
	if err != nil {
		t.Fatal(err)
	}

	if def.WALRetention != "7d" {
		t.Fatalf("code overrode YAML wal_retention: %+v", def)
	}

	def, _ = c.Ensure(catalog.Def{Name: "plain"}, catalog.FromCode)

	if def.WALRetention != "" {
		t.Fatalf("default must keep the WAL forever: %+v", def)
	}
}

func TestIDSettingIsInvalid(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	_, err := c.Ensure(catalog.Def{Name: "calls", LegacyID: "call_id"}, catalog.FromCode)
	if !errors.Is(err, catalog.ErrInvalid) || !strings.Contains(err.Error(), "unique") {
		t.Fatalf("err = %v, want catalog_invalid that points to unique", err)
	}
}

func TestIsPeriod(t *testing.T) {
	for _, c := range []struct {
		by, suffix string
		want       bool
	}{
		{"day", "2026-11-07", true},
		{"day", "2026-11-7", false},
		{"day", "2026-02-30", false},
		{"week", "2026-w45", true},
		{"week", "2026-w00", false},
		{"week", "2026-w5", false},
		{"month", "2026-11", true},
		{"month", "2026-13", false},
		{"year", "2026", true},
		{"year", "26", false},
		{"hour", "2026", false},
	} {
		if got := catalog.IsPeriod(c.by, c.suffix); got != c.want {
			t.Errorf("IsPeriod(%q, %q) = %v", c.by, c.suffix, got)
		}
	}
}
