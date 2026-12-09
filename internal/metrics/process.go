package metrics

import (
	"fmt"
	"io"
	"runtime"
)

// WriteProcess prints the series of this process: the CPU time, the
// resident memory and the CPUs it may use. The values are read here, when
// /_metrics is asked, so they cost nothing between two scrapes. A series that
// the OS gives no exact and cheap value for is left out, not given as 0.
func WriteProcess(w io.Writer) {
	if sec, ok := cpuSeconds(); ok {
		fmt.Fprintf(w, "# TYPE process_cpu_seconds_total counter\nprocess_cpu_seconds_total %g\n", sec)
	}

	if rss, ok := residentBytes(); ok {
		fmt.Fprintf(w, "# TYPE process_resident_memory_bytes gauge\nprocess_resident_memory_bytes %d\n", rss)
	}

	fmt.Fprintf(w, "# TYPE ndb_cpus gauge\nndb_cpus %d\n", runtime.GOMAXPROCS(0))
}
