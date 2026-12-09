//go:build !unix

package metrics

// cpuSeconds is not given outside unix.
func cpuSeconds() (float64, bool) {
	return 0, false
}
