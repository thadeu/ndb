package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorded is one request that the fake daemon got.
type recorded struct {
	Method, Path, Body string
	Header             http.Header
}

// fakeDaemon answers the routes of the shell with fixed bodies and keeps
// every request, for golden checks.
type fakeDaemon struct {
	mu   sync.Mutex
	reqs []recorded
	srv  *httptest.Server
}

func newFakeDaemon(t *testing.T) *fakeDaemon {
	t.Helper()

	f := &fakeDaemon{}

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))

	t.Cleanup(f.srv.Close)

	return f
}

func (f *fakeDaemon) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	p := r.URL.Path

	if r.URL.RawQuery != "" {
		p += "?" + r.URL.RawQuery
	}

	if r.URL.Path != "/_health" {
		f.mu.Lock()
		f.reqs = append(f.reqs, recorded{Method: r.Method, Path: p, Body: string(body), Header: r.Header.Clone()})
		f.mu.Unlock()
	}

	switch {
	case r.URL.Path == "/_health":
		io.WriteString(w, `{"status":"ok"}`)
	case r.URL.Path == "/_databases":
		io.WriteString(w, `{"databases":[{"name":"default","collections":3},{"name":"billion","collections":1}]}`)
	case r.URL.Path == "/_collections":
		io.WriteString(w, `{"collections":[{"name":"calls"},{"name":"logs-2025-10"},{"name":"logs-2025-11"}]}`)
	case r.URL.Path == "/_stats":
		io.WriteString(w, `{"collections":[{"name":"calls","segments":2,"total":10},{"name":"other","segments":1}],"totals":{"collections":2}}`)
	case strings.HasSuffix(r.URL.Path, "/_search"), strings.HasSuffix(r.URL.Path, "/_aggregate"):
		io.WriteString(w, "{\"_id\":\"a\",\"n\":1}\n{\"_id\":\"b\",\"n\":2}\n")
	case strings.HasSuffix(r.URL.Path, "/_count"):
		io.WriteString(w, `{"count":1234}`)
	case strings.HasSuffix(r.URL.Path, "/_watch"):
		io.WriteString(w, "{\"heartbeat\":true}\n{\"pos\":\"e1.1\",\"op\":\"put\",\"_id\":\"c1\"}\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	case r.URL.Path == "/missing":
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"unknown_collection","message":"no collection missing"}}`)
	default:
		io.WriteString(w, `{"ok":true}`)
	}
}

func (f *fakeDaemon) requests() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]recorded(nil), f.reqs...)
}

func (f *fakeDaemon) reset() {
	f.mu.Lock()
	f.reqs = nil
	f.mu.Unlock()
}

// testShell is a shell on the fake daemon that writes to out.
func testShell(t *testing.T, f *fakeDaemon, out io.Writer) *shell {
	t.Helper()

	c, err := newAPIClient(f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	return &shell{c: c, shown: f.srv.URL, out: out, errOut: out, mode: "table", colls: map[string][]string{}, watchContext: interruptContext}
}

func TestShellSplit(t *testing.T) {
	cases := []struct {
		line string
		want []string
	}{
		{"find calls", []string{"find", "calls"}},
		{`find calls {"a": "}"} limit 5;`, []string{"find", "calls", `{"a": "}"}`, "limit", "5"}},
		{"drop 'logs-2025-*'", []string{"drop", "logs-2025-*"}},
		{"insert c [{\"a\":1},\n {\"a\":2}]", []string{"insert", "c", "[{\"a\":1},\n {\"a\":2}]"}},
		{"  ;  ", nil},
	}

	for _, tc := range cases {
		toks, err := splitShell(tc.line)
		if err != nil {
			t.Fatalf("%q: %v", tc.line, err)
		}

		var got []string

		for _, tk := range toks {
			got = append(got, tk.text)
		}

		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%q: got %q, want %q", tc.line, got, tc.want)
		}
	}
}

func TestShellOpen(t *testing.T) {
	cases := map[string]bool{
		"find c {":                  true,
		"find c {\"a\": [1,":        true,
		"find c {\"a\": \"}\"":      true,
		"find c {\"a\": \"}\"}":     false,
		"drop '{'":                  false,
		"insert c [{\"a\":1}]":      false,
		"count c {\"s\": \"\\\"{\"": true,
	}

	for text, want := range cases {
		if got := shellOpen(text); got != want {
			t.Errorf("%q: open %v, want %v", text, got, want)
		}
	}
}

func TestShellBadJSONSendsNothing(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	err := s.exec(`find calls {"a": 1,}`)

	if err == nil || !strings.Contains(err.Error(), "column 20") || !strings.HasPrefix(shellErrorLine(err), "error: client: ") {
		t.Fatalf("err = %v", err)
	}

	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d requests went out", n)
	}
}

func TestShellReadRoutes(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	cases := []struct {
		cmd, method, path, body string
	}{
		{"\\l", "GET", "/_databases", ""},
		{"\\dt", "GET", "/_collections", ""},
		{"\\d calls", "GET", "/calls", ""},
		{`find calls {"s":"done"} sort {"at":-1} limit 5 skip 2`, "POST", "/calls/_search", `{"limit":5,"query":{"s":"done"},"skip":2,"sort":{"at":-1}}`},
		{"find calls", "POST", "/calls/_search", "{}"},
		{`select calls {"s":"done"} sort {"at":-1} limit 5`, "POST", "/calls/_search", `{"limit":5,"query":{"s":"done"},"sort":{"at":-1}}`},
		{`count calls {"s":"open"}`, "POST", "/calls/_count", `{"query":{"s":"open"}}`},
		{`aggregate calls [{"$group":{"_id":"$s"}}]`, "POST", "/calls/_aggregate", `{"pipeline":[{"$group":{"_id":"$s"}}]}`},
		{"get calls a/b", "GET", "/calls/_doc/a%2Fb", ""},
	}

	for _, tc := range cases {
		f.reset()

		if err := s.exec(tc.cmd); err != nil {
			t.Fatalf("%s: %v", tc.cmd, err)
		}

		reqs := f.requests()

		if len(reqs) != 1 {
			t.Fatalf("%s: %d requests", tc.cmd, len(reqs))
		}

		r := reqs[0]

		if r.Method != tc.method || r.Header.Get("User-Agent") == "" || !strings.HasPrefix(r.Header.Get("User-Agent"), "ndb-cli/") {
			t.Errorf("%s: %s %s, UA %q", tc.cmd, r.Method, r.Path, r.Header.Get("User-Agent"))
		}

		if r.Path != tc.path && !strings.HasPrefix(r.Path, strings.Replace(tc.path, "%2F", "/", 1)) {
			t.Errorf("%s: path %s, want %s", tc.cmd, r.Path, tc.path)
		}

		if r.Body != tc.body {
			t.Errorf("%s: body %s, want %s", tc.cmd, r.Body, tc.body)
		}
	}
}

func TestShellUseDatabase(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	if err := s.exec("\\c missing"); err == nil || !strings.Contains(err.Error(), "no database") {
		t.Fatalf("err = %v", err)
	}

	if s.database() != "default" {
		t.Fatalf("database = %s", s.database())
	}

	if err := s.exec("\\c billion"); err != nil {
		t.Fatal(err)
	}

	f.reset()

	if err := s.exec("count calls"); err != nil {
		t.Fatal(err)
	}

	if got := f.requests()[0].Header.Get("Ndb-Database"); got != "billion" {
		t.Fatalf("Ndb-Database = %q", got)
	}
}

func TestShellOutputModes(t *testing.T) {
	f := newFakeDaemon(t)

	var out bytes.Buffer

	s := testShell(t, f, &out)

	if err := s.exec("find calls"); err != nil {
		t.Fatal(err)
	}

	if out.String() != "{\"_id\":\"a\",\"n\":1}\n{\"_id\":\"b\",\"n\":2}\n" {
		t.Fatalf("pipe output = %q", out.String())
	}

	s.tty = true

	out.Reset()

	if err := s.exec("find calls"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "2 rows") || strings.Contains(out.String(), "{") {
		t.Fatalf("table output = %q", out.String())
	}

	_ = s.exec("\\x")

	out.Reset()

	if err := s.exec("find calls"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "\"_id\": \"a\"") {
		t.Fatalf("json output = %q", out.String())
	}

	s.mode = "table"

	out.Reset()

	if err := s.exec("count calls"); err != nil {
		t.Fatal(err)
	}

	if strings.TrimSpace(out.String()) != "1,234" {
		t.Fatalf("count output = %q", out.String())
	}
}

func TestShellInsert(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	if err := s.exec(`insert calls {"a":1}`); err != nil {
		t.Fatal(err)
	}

	if err := s.exec(`insert calls [{"a":1},{"a":2}]`); err != nil {
		t.Fatal(err)
	}

	reqs := f.requests()

	if reqs[0].Path != "/calls/_doc" || reqs[0].Body != `{"a":1}` {
		t.Errorf("insert one: %s %s", reqs[0].Path, reqs[0].Body)
	}

	if reqs[1].Path != "/calls/_bulk" || reqs[1].Body != `{"docs":[{"a":1},{"a":2}]}` {
		t.Errorf("insert many: %s %s", reqs[1].Path, reqs[1].Body)
	}
}

// answer makes an ask that types each answer in turn and notes the prompts.
func answer(prompts *[]string, answers ...string) func(string) (string, error) {
	return func(p string) (string, error) {
		*prompts = append(*prompts, p)

		a := answers[0]
		answers = answers[1:]

		return a, nil
	}
}

func deletes(reqs []recorded) []string {
	var out []string

	for _, r := range reqs {
		if r.Method == http.MethodDelete {
			out = append(out, r.Path)
		}
	}

	return out
}

func TestShellDropAsksTheName(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	var prompts []string

	s.ask = answer(&prompts, "call", "calls")

	if err := s.exec("drop calls"); err == nil {
		t.Fatal("a wrong name dropped")
	}

	if d := deletes(f.requests()); len(d) != 0 {
		t.Fatalf("sent %v", d)
	}

	if err := s.exec("drop calls"); err != nil {
		t.Fatal(err)
	}

	if d := deletes(f.requests()); len(d) != 1 || d[0] != "/calls?confirm=calls" {
		t.Fatalf("sent %v", d)
	}
}

func TestShellDropPattern(t *testing.T) {
	f := newFakeDaemon(t)

	var out bytes.Buffer

	s := testShell(t, f, &out)

	var prompts []string

	s.ask = answer(&prompts, "2")

	if err := s.exec("drop 'logs-2025-*'"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "2 collections: logs-2025-10, logs-2025-11") || prompts[0] != "Type 2 to drop them: " {
		t.Fatalf("out %q, prompts %q", out.String(), prompts)
	}

	d := deletes(f.requests())

	if len(d) != 2 || d[0] != "/logs-2025-10?confirm=logs-2025-10" || d[1] != "/logs-2025-11?confirm=logs-2025-11" {
		t.Fatalf("sent %v", d)
	}

	if strings.Count(out.String(), ": dropped") != 2 {
		t.Fatalf("out %q", out.String())
	}
}

func TestShellManyWritesAsk(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	for _, cmd := range []string{"delete calls {}", `delete calls {"a":1} many`, `update calls {"a":1} {"$set":{"b":1}} many`, "truncate calls"} {
		var prompts []string

		s.ask = answer(&prompts, "no")

		if err := s.exec(cmd); err == nil || len(prompts) != 1 {
			t.Errorf("%s: err %v, prompts %q", cmd, err, prompts)
		}
	}

	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d requests", n)
	}

	s.ask, s.yes = nil, true

	if err := s.exec(`update calls {"a":1} {"$set":{"b":1}} many upsert`); err != nil {
		t.Fatal(err)
	}

	if b := f.requests()[0].Body; b != `{"many":true,"query":{"a":1},"update":{"$set":{"b":1}},"upsert":true}` {
		t.Fatalf("body %s", b)
	}

	s.yes = false

	if err := s.exec(`delete calls {"a":1}`); err != nil {
		t.Fatalf("a one-document delete asked: %v", err)
	}
}

func TestShellReadOnly(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	s.readOnly, s.yes = true, true

	for _, cmd := range []string{`insert c {"a":1}`, `update c {"a":1} {"$set":{"a":2}}`, `delete c {"a":1}`, "truncate c", "drop c"} {
		if err := s.exec(cmd); err == nil || !strings.Contains(err.Error(), "-read-only") {
			t.Errorf("%s: err %v", cmd, err)
		}
	}

	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d requests", n)
	}

	if err := s.exec("count c"); err != nil {
		t.Fatal(err)
	}
}

func TestShellScriptDestructiveNeedsYes(t *testing.T) {
	f := newFakeDaemon(t)

	var out, errOut bytes.Buffer

	err := shellMain([]string{f.srv.URL, "-c", "drop calls"}, strings.NewReader(""), &out, &errOut)

	if err == nil || !strings.Contains(errOut.String(), "add -yes") {
		t.Fatalf("err %v, stderr %q", err, errOut.String())
	}

	if d := deletes(f.requests()); len(d) != 0 {
		t.Fatalf("sent %v", d)
	}

	if err := shellMain([]string{f.srv.URL, "-yes", "-c", "drop calls"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatal(err)
	}

	if d := deletes(f.requests()); len(d) != 1 {
		t.Fatalf("sent %v", d)
	}
}

func TestShellTokenAndDatabase(t *testing.T) {
	f := newFakeDaemon(t)
	raw := strings.Replace(f.srv.URL, "http://", "tcp://:s3cret@", 1) + "/billion"

	var out, errOut bytes.Buffer

	if err := shellMain([]string{raw, "-c", "count calls", "-c", "\\d missing"}, strings.NewReader(""), &out, &errOut); err == nil {
		t.Fatal("want the error of the second command")
	}

	r := f.requests()[0]

	if r.Header.Get("Authorization") != "Bearer s3cret" || r.Header.Get("Ndb-Database") != "billion" {
		t.Fatalf("headers %v", r.Header)
	}

	if strings.Contains(out.String()+errOut.String(), "s3cret") {
		t.Fatalf("token in the output: %q %q", out.String(), errOut.String())
	}

	c, _ := newAPIClient(raw)
	s := &shell{c: c, shown: redactURL(raw)}

	if b := s.banner(); !strings.Contains(b, "tcp://***@") || strings.Contains(b, "s3cret") || !strings.Contains(b, "db billion") {
		t.Fatalf("banner %q", b)
	}
}

func TestShellNoDaemon(t *testing.T) {
	dir, err := os.MkdirTemp("", "ndbt")
	if err != nil {
		t.Fatal(err)
	}

	defer os.RemoveAll(dir)

	sock := filepath.Join(dir, "none.sock")
	cfg := filepath.Join(dir, "ndb.yml")

	if err := os.WriteFile(cfg, []byte("listen:\n  unix: "+sock+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NDB_URL", "")

	errShell := shellMain([]string{"-config", cfg, "-c", "\\l"}, strings.NewReader(""), io.Discard, io.Discard)
	errQuery := query([]string{"-config", cfg, "calls"}, io.Discard)

	if errShell == nil || errQuery == nil {
		t.Fatalf("shell %v, query %v", errShell, errQuery)
	}

	if strings.TrimPrefix(errShell.Error(), "shell: ") != strings.TrimPrefix(errQuery.Error(), "query: ") {
		t.Fatalf("shell %q, query %q", errShell, errQuery)
	}

	if err := shellMain([]string{"unix://" + sock, "-c", "\\l"}, strings.NewReader(""), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "no running daemon answers") {
		t.Fatalf("err %v", err)
	}
}

func TestShellDefaultSocket(t *testing.T) {
	dir := t.TempDir()

	seedDataDir(t, dir)

	sock, _ := startDaemon(t, dir)
	cfg := filepath.Join(filepath.Dir(sock), "ndb.yml")

	if err := os.WriteFile(cfg, []byte("listen:\n  unix: "+sock+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NDB_URL", "")
	t.Setenv("NDB_TOKEN", "")

	var out bytes.Buffer

	script := "# a comment\ncount orders\nfind orders {\n  \"customer\": \"c1\"\n}\n"

	if err := shellMain([]string{"-config", cfg}, strings.NewReader(script), &out, io.Discard); err != nil {
		t.Fatal(err)
	}

	want := "{\"count\":3}\n{\"_id\":\"orders-1\",\"customer\":\"c1\"}\n"

	if out.String() != want {
		t.Fatalf("out %q, want %q", out.String(), want)
	}
}

func TestShellScriptMode(t *testing.T) {
	f := newFakeDaemon(t)

	var out, errOut bytes.Buffer

	if err := shellMain([]string{f.srv.URL, "-c", "count a", "-c", "count b"}, strings.NewReader(""), &out, &errOut); err != nil {
		t.Fatal(err)
	}

	reqs := f.requests()

	if len(reqs) != 2 || reqs[0].Path != "/a/_count" || reqs[1].Path != "/b/_count" {
		t.Fatalf("requests %v", reqs)
	}

	f.reset()

	err := shellMain([]string{f.srv.URL}, strings.NewReader("\\d missing\ncount a\n"), &out, &errOut)

	if err == nil || len(f.requests()) != 1 || !strings.Contains(errOut.String(), "error: unknown_collection: no collection missing") {
		t.Fatalf("err %v, %d requests, stderr %q", err, len(f.requests()), errOut.String())
	}

	f.reset()

	err = shellMain([]string{f.srv.URL, "-continue"}, strings.NewReader("\\d missing\ncount a\n"), &out, &errOut)

	if err == nil || len(f.requests()) != 2 {
		t.Fatalf("-continue: err %v, %d requests", err, len(f.requests()))
	}

	f.reset()

	if err := shellMain([]string{f.srv.URL, "-c", "\\q", "-c", "count a"}, strings.NewReader(""), &out, &errOut); err != nil || len(f.requests()) != 0 {
		t.Fatalf("\\q: err %v, %d requests", err, len(f.requests()))
	}
}

// syncBuffer is a bytes.Buffer that a watch may write while the test reads.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func TestShellWatchStopsOnInterrupt(t *testing.T) {
	f := newFakeDaemon(t)

	var out syncBuffer

	s := testShell(t, f, &out)

	ctx, cancel := context.WithCancel(context.Background())

	s.watchContext = func() (context.Context, context.CancelFunc) { return ctx, cancel }

	done := make(chan error, 1)

	go func() { done <- s.exec(`watch calls {"s":"failed"}`) }()

	deadline := time.Now().Add(5 * time.Second)

	for !strings.Contains(out.String(), "e1.1") {
		if time.Now().After(deadline) {
			t.Fatalf("no event: %q", out.String())
		}

		time.Sleep(10 * time.Millisecond)
	}

	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if strings.Contains(out.String(), "heartbeat") {
		t.Fatalf("heartbeat printed: %q", out.String())
	}

	for _, r := range f.requests() {
		if strings.HasSuffix(r.Path, "/_ack") {
			t.Fatal("the shell acked")
		}
	}

	var body map[string]any

	_ = json.Unmarshal([]byte(f.requests()[0].Body), &body)

	if body["consumer"] != shellConsumer || body["from"] != "now" {
		t.Fatalf("body %v", body)
	}
}

func TestShellStats(t *testing.T) {
	f := newFakeDaemon(t)

	var out bytes.Buffer

	s := testShell(t, f, &out)

	s.tty = true

	if err := s.exec("stats calls"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "calls") || strings.Contains(out.String(), "other") {
		t.Fatalf("out %q", out.String())
	}

	out.Reset()

	if err := s.exec("stats"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out.String(), "other") {
		t.Fatalf("out %q", out.String())
	}
}

func TestShellComplete(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	cases := map[string]string{
		"fi":             "find ",
		"find ca":        "find calls ",
		"find logs":      "find logs-2025-1",
		"\\c bi":         "\\c billion ",
		"\\dt":           "\\dt ",
		"count calls {}": "count calls {}",
	}

	for in, want := range cases {
		got, _, ok := s.complete(in, len(in), '\t')

		if !ok {
			got = in
		}

		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}

	collections := func() int {
		n := 0

		for _, r := range f.requests() {
			if r.Path == "/_collections" {
				n++
			}
		}

		return n
	}

	before := collections()

	s.complete("find c", 6, '\t')

	if collections() != before {
		t.Fatal("the cache did not hold")
	}

	s.yes = true

	if err := s.exec("drop calls"); err != nil {
		t.Fatal(err)
	}

	s.complete("find c", 6, '\t')

	if collections() != before+1 {
		t.Fatal("drop did not reload the cache")
	}
}

func TestShellHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hist")

	t.Setenv("NDB_HISTORY", path)

	h := openShellHistory()

	for i := 0; i < 600; i++ {
		h.Add("count c" + strings.Repeat("x", i%3))
	}

	h.paused = true
	h.Add("calls")
	h.paused = false

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode().Perm())
	}

	data, _ := os.ReadFile(path)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")

	if len(lines) != shellHistoryMax || strings.Contains(string(data), "calls") {
		t.Fatalf("%d lines", len(lines))
	}

	if again := openShellHistory(); again.Len() != shellHistoryMax || again.At(0) != h.At(0) {
		t.Fatal("reload differs")
	}

	t.Setenv("NDB_HISTORY", "")

	if openShellHistory() != nil {
		t.Fatal("an empty NDB_HISTORY keeps a history")
	}
}
