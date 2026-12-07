package config

import (
	"os"
	"strconv"
	"strings"
)

// MemoryLimit is the Go heap soft limit when neither memory_limit nor
// GOMEMLIMIT is set: 70% of the memory of the container (cgroup v2 or v1),
// so the rest holds the stacks, the buffers and the page cache; or
// DefaultMemoryLimit outside a container.
func MemoryLimit() int64 {
	return MemoryLimitFor(CgroupMemory("/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory/memory.limit_in_bytes"))
}

// MemoryLimitFor is MemoryLimit for a container of cgroup bytes; 0 is no
// container limit.
func MemoryLimitFor(cgroup int64) int64 {
	if cgroup <= 0 {
		return DefaultMemoryLimit
	}

	return cgroup * 7 / 10
}

// CgroupMemory reads the memory limit of a cgroup v2 (memory.max) or v1
// (memory.limit_in_bytes): 0 is no limit. A v1 group without a limit holds
// a number near the largest int64.
func CgroupMemory(v2, v1 string) int64 {
	b, err := os.ReadFile(v2)

	if err != nil {
		b, err = os.ReadFile(v1)
	}

	if err != nil {
		return 0
	}

	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)

	if err != nil || n <= 0 || n > 1<<60 {
		return 0
	}

	return n
}
