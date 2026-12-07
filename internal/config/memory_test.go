package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thadeu/ndb/internal/config"
)

func TestMemoryLimitFollowsTheContainer(t *testing.T) {
	for _, tc := range []struct {
		cgroup, want int64
	}{
		{0, config.DefaultMemoryLimit},
		{1 << 30, 1 << 30 * 7 / 10},
		{512 << 20, 512 << 20 * 7 / 10},
		{16 << 30, 16 << 30 * 7 / 10},
	} {
		if got := config.MemoryLimitFor(tc.cgroup); got != tc.want {
			t.Fatalf("cgroup %d: got %d, want %d", tc.cgroup, got, tc.want)
		}
	}
}

func TestCgroupMemoryReadsV2AndV1(t *testing.T) {
	dir := t.TempDir()
	v2 := filepath.Join(dir, "memory.max")
	v1 := filepath.Join(dir, "memory.limit_in_bytes")

	put := func(path, body string) {
		_ = os.Remove(path)

		if body == "" {
			return
		}

		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		v2, v1 string
		want   int64
	}{
		{v2: "1073741824\n", want: 1 << 30},
		{v2: "max\n", want: 0},
		{v1: "536870912\n", want: 512 << 20},
		{v1: "9223372036854771712\n", want: 0},
		{want: 0},
	} {
		put(v2, tc.v2)
		put(v1, tc.v1)

		if got := config.CgroupMemory(v2, v1); got != tc.want {
			t.Fatalf("%+v: got %d, want %d", tc, got, tc.want)
		}
	}
}
