package metrics

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

func TestCPUSecondsDoesNotGoDown(t *testing.T) {
	first, ok := cpuSeconds()

	if !ok {
		t.Skip("this OS gives no CPU time")
	}

	burn()

	second, _ := cpuSeconds()

	if first < 0 || second < first {
		t.Fatalf("cpu seconds went from %g to %g", first, second)
	}

	if second == 0 {
		t.Fatal("cpu seconds are 0 after some work")
	}
}

func TestResidentBytes(t *testing.T) {
	rss, ok := residentBytes()

	if runtime.GOOS == "linux" && !ok {
		t.Fatal("linux gives no resident memory")
	}

	if ok && rss <= 0 {
		t.Fatalf("resident memory is %d", rss)
	}
}

func TestWriteProcess(t *testing.T) {
	var buf bytes.Buffer

	WriteProcess(&buf)

	text := buf.String()

	if !strings.Contains(text, "# TYPE ndb_cpus gauge\nndb_cpus ") {
		t.Fatalf("no ndb_cpus:\n%s", text)
	}

	if _, ok := cpuSeconds(); ok && !strings.Contains(text, "# TYPE process_cpu_seconds_total counter\nprocess_cpu_seconds_total ") {
		t.Fatalf("no process_cpu_seconds_total:\n%s", text)
	}

	_, ok := residentBytes()

	if got := strings.Contains(text, "process_resident_memory_bytes"); got != ok {
		t.Fatalf("process_resident_memory_bytes shown = %v, given by the OS = %v:\n%s", got, ok, text)
	}
}

// burn spends a little CPU, so the clock of the process moves.
func burn() {
	x := 0

	for i := range 50_000_000 {
		x += i % 7
	}

	runtime.KeepAlive(x)
}
