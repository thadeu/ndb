//go:build !linux

package metrics

// residentBytes is not given outside Linux: getrusage gives only the peak
// (macOS, the BSDs), and the current value needs cgo or a second process.
func residentBytes() (int64, bool) {
	return 0, false
}
