package server_test

import (
	"bufio"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// The process series of /_metrics: CPU time, resident memory, CPUs and
// open connections. They are read when /_metrics is asked.
func TestMetricsGivesTheProcess(t *testing.T) {
	client := unixServer(t)

	first := scrape(t, client)

	burnCPU()

	second := scrape(t, client)

	if cpus, ok := first["ndb_cpus"]; !ok || cpus < 1 || cpus != float64(runtime.GOMAXPROCS(0)) {
		t.Fatalf("ndb_cpus = %v (given %v), want %d", cpus, ok, runtime.GOMAXPROCS(0))
	}

	if conns := second["ndb_open_connections"]; conns < 1 {
		t.Fatalf("ndb_open_connections = %v while a connection is open", conns)
	}

	cpu1, ok1 := first["process_cpu_seconds_total"]
	cpu2, ok2 := second["process_cpu_seconds_total"]

	if !ok1 || !ok2 {
		t.Fatalf("no process_cpu_seconds_total: %v %v", first, second)
	}

	if cpu2 < cpu1 || cpu2 <= 0 {
		t.Fatalf("process_cpu_seconds_total went from %g to %g", cpu1, cpu2)
	}

	rss, ok := second["process_resident_memory_bytes"]

	if runtime.GOOS == "linux" && (!ok || rss <= 0) {
		t.Fatalf("process_resident_memory_bytes = %v (given %v)", rss, ok)
	}

	if runtime.GOOS != "linux" && ok {
		t.Fatalf("process_resident_memory_bytes given on %s, where there is no exact source", runtime.GOOS)
	}
}

// scrape reads the series with no labels of GET /_metrics.
func scrape(t *testing.T, client *http.Client) map[string]float64 {
	t.Helper()

	res, err := client.Get("http://ndb/_metrics")
	if err != nil {
		t.Fatal(err)
	}

	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]float64{}
	lines := bufio.NewScanner(strings.NewReader(string(body)))

	for lines.Scan() {
		name, value, found := strings.Cut(lines.Text(), " ")

		if !found || strings.HasPrefix(name, "#") || strings.Contains(name, "{") {
			continue
		}

		v, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("%s: %v", lines.Text(), err)
		}

		out[name] = v
	}

	return out
}

func burnCPU() {
	x := 0

	for i := range 50_000_000 {
		x += i % 7
	}

	runtime.KeepAlive(x)
}
