package prio

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCPULimitReadsTheCgroupQuota(t *testing.T) {
	dir := t.TempDir()

	for _, tc := range []struct {
		v2, quota, period string
		want              float64
	}{
		{v2: "100000 100000\n", want: 1},
		{v2: "150000 100000\n", want: 1.5},
		{v2: "max 100000\n", want: 0},
		{quota: "50000\n", period: "100000\n", want: 0.5},
		{quota: "-1\n", period: "100000\n", want: 0},
		{want: 0},
	} {
		v2 := filepath.Join(dir, "cpu.max")
		v1q := filepath.Join(dir, "cpu.cfs_quota_us")
		v1p := filepath.Join(dir, "cpu.cfs_period_us")

		for _, f := range []struct{ path, body string }{{v2, tc.v2}, {v1q, tc.quota}, {v1p, tc.period}} {
			_ = os.Remove(f.path)

			if f.body != "" {
				if err := os.WriteFile(f.path, []byte(f.body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}

		if got := cpuLimit(v2, v1q, v1p); got != tc.want {
			t.Fatalf("%+v: got %v, want %v", tc, got, tc.want)
		}
	}
}

func TestCPUsTakeTheCgroupLimitUnderGOMAXPROCS(t *testing.T) {
	for _, tc := range []struct {
		procs int
		limit float64
		want  int64
	}{
		{2, 1, 1},
		{2, 1.5, 2},
		{8, 0, 8},
		{4, 0.5, 1},
		{2, 6, 2},
	} {
		if got := cpusOf(tc.procs, tc.limit); got != tc.want {
			t.Fatalf("%+v: got %d", tc, got)
		}
	}
}
