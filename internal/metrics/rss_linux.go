package metrics

import (
	"bytes"
	"os"
	"strconv"
)

// residentBytes is the resident memory of the process: the second field of
// /proc/self/statm, in pages.
func residentBytes() (int64, bool) {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, false
	}

	fields := bytes.Fields(statm)

	if len(fields) < 2 {
		return 0, false
	}

	pages, err := strconv.ParseInt(string(fields[1]), 10, 64)
	if err != nil {
		return 0, false
	}

	return pages * int64(os.Getpagesize()), true
}
