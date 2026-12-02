package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/thadeu/ndb/internal/catalog"
	"github.com/thadeu/ndb/internal/tui"
)

const shellHelp = `Meta commands:
  \l                  list the databases
  \c <db>             use another database
  \dt [pattern]       list the collections
  \d <coll>           show one collection
  \x                  switch between table and JSON output
  \json               print raw NDJSON
  \refresh            reload the names for tab completion
  \sql                switch SQL mode on or off (-sql at start)
  \explain <sql>      print the request of a SQL statement; send nothing
  \q                  quit (or Ctrl-D)

Commands (JSON values as typed; the daemon checks them):
  find <coll> [query] [sort {..}] [limit n] [skip n]
  select <coll> ...             the same as find
  count <coll> [query]
  aggregate <coll> [pipeline]
  get <coll> <_id>
  insert <coll> {doc} | [docs]
  update <coll> <query> <update> [many] [upsert]
  delete <coll> <query> [many]
  truncate <coll>
  drop <coll|pattern>...
  watch <coll> [query]          Ctrl-C stops it
  stats [coll]

SQL mode (end a statement with ; or an empty line):
  select a, b | * | count(*) from [<db>.]<coll|pattern>
    [where ...] [group by ...] [order by a desc] [limit n] [offset n]
  update <coll> set a = 1 [where ...]        asks first: every match
  delete from <coll> [where ...]             asks first: every match
  insert into <coll> (a, b) values (1, 'x'), ...
`

// shellWrites are the verbs that -read-only refuses.
var shellWrites = map[string]bool{"insert": true, "update": true, "delete": true, "truncate": true, "drop": true}

// shellVerbs are the words that tab completes first.
var shellVerbs = []string{
	"\\c", "\\d", "\\dt", "\\explain", "\\json", "\\l", "\\q", "\\refresh", "\\sql", "\\x", "\\?",
	"aggregate", "count", "delete", "drop", "find", "get", "help", "insert", "select", "stats", "truncate", "update", "watch",
}

// shellCollVerbs take a collection name as the first argument.
var shellCollVerbs = map[string]bool{
	"\\d": true, "aggregate": true, "count": true, "delete": true, "drop": true, "find": true, "get": true,
	"insert": true, "select": true, "stats": true, "truncate": true, "update": true, "watch": true,
}

// exec runs one command.
func (s *shell) exec(line string) error {
	if s.sqlLine(line) {
		return s.execSQL(line)
	}

	if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "\\explain"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\n') {
		return s.explain(rest)
	}

	toks, err := splitShell(line)
	if err != nil {
		return fmt.Errorf("client: %w", err)
	}

	if len(toks) == 0 {
		return nil
	}

	verb, args := toks[0].text, toks[1:]

	if s.readOnly && shellWrites[verb] {
		return fmt.Errorf("client: -read-only: %s is a write; nothing was sent", verb)
	}

	switch verb {
	case "\\q", "\\quit", "quit", "exit":
		return errShellQuit
	case "\\?", "help":
		s.printf("%s", shellHelp)

		return nil
	case "\\x":
		s.mode = map[string]string{"table": "json", "json": "table", "ndjson": "table"}[s.mode]
		s.println("output:", s.mode)

		return nil
	case "\\json":
		s.mode = "ndjson"
		s.println("output: ndjson")

		return nil
	case "\\sql":
		s.toggleSQL()

		return nil
	case "\\refresh":
		s.colls, s.dbs = map[string][]string{}, nil

		return nil
	case "\\l":
		return s.listDatabases()
	case "\\c":
		return s.useDatabase(args)
	case "\\dt":
		return s.listCollections(args)
	case "\\d":
		return s.describe(args)
	}

	return s.execData(verb, args)
}

func (s *shell) execData(verb string, args []shellToken) error {
	switch verb {
	case "find", "select":
		return s.find(args)
	case "count":
		return s.count(args)
	case "aggregate":
		return s.aggregate(args)
	case "get":
		return s.get(args)
	case "insert":
		return s.insert(args)
	case "update":
		return s.update(args)
	case "delete":
		return s.deleteDocs(args)
	case "truncate":
		return s.truncate(args)
	case "drop":
		return s.drop(args)
	case "watch":
		return s.watch(args)
	case "stats":
		return s.stats(args)
	}

	return fmt.Errorf("client: unknown command %q; type \\? for help", verb)
}

func collPath(name string) string {
	return "/" + url.PathEscape(name)
}

// collArg reads the collection name, the first argument of verb.
func collArg(verb string, args []shellToken) (string, []shellToken, error) {
	if len(args) == 0 || args[0].json {
		return "", nil, fmt.Errorf("client: %s needs a collection name; type \\? for help", verb)
	}

	return args[0].text, args[1:], nil
}

// jsonArg reads an optional JSON value of the kind open ('{' or '[').
func jsonArg(what string, args []shellToken, open byte) (json.RawMessage, []shellToken, error) {
	if len(args) == 0 || !args[0].json {
		return nil, args, nil
	}

	if args[0].text[0] != open {
		kind := map[byte]string{'{': "object", '[': "array"}[open]

		return nil, nil, fmt.Errorf("client: column %d: %s must be a JSON %s", args[0].col, what, kind)
	}

	return json.RawMessage(args[0].text), args[1:], nil
}

// words reads the bare words left (many, upsert).
func words(verb string, args []shellToken, allowed ...string) (map[string]bool, error) {
	out := map[string]bool{}

	for _, a := range args {
		ok := !a.json && contains(allowed, a.text)

		if !ok {
			return nil, fmt.Errorf("client: column %d: %s does not take %q", a.col, verb, a.text)
		}

		out[a.text] = true
	}

	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}

	return false
}

func (s *shell) find(args []shellToken) error {
	coll, rest, err := collArg("find", args)
	if err != nil {
		return err
	}

	body := map[string]any{}

	q, rest, err := jsonArg("the query", rest, '{')
	if err != nil {
		return err
	}

	if q != nil {
		body["query"] = q
	}

	for len(rest) > 0 {
		key := rest[0]

		if len(rest) < 2 {
			return fmt.Errorf("client: column %d: %s needs a value", key.col, key.text)
		}

		val := rest[1]

		switch {
		case key.text == "sort" && val.json && val.text[0] == '{':
			body["sort"] = json.RawMessage(val.text)
		case key.text == "limit" || key.text == "skip":
			n, err := strconv.Atoi(val.text)
			if err != nil || n < 0 {
				return fmt.Errorf("client: column %d: %s wants a number, got %q", val.col, key.text, val.text)
			}

			body[key.text] = n
		default:
			return fmt.Errorf("client: column %d: find takes sort {..}, limit n and skip n, not %q", key.col, key.text)
		}

		rest = rest[2:]
	}

	return s.rowsCall(collPath(coll)+"/_search", body)
}

func (s *shell) aggregate(args []shellToken) error {
	coll, rest, err := collArg("aggregate", args)
	if err != nil {
		return err
	}

	p, rest, err := jsonArg("the pipeline", rest, '[')
	if err != nil {
		return err
	}

	if _, err := words("aggregate", rest); err != nil {
		return err
	}

	if p == nil {
		p = json.RawMessage("[]")
	}

	return s.rowsCall(collPath(coll)+"/_aggregate", map[string]any{"pipeline": p})
}

func (s *shell) rowsCall(path string, body map[string]any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}

	r, err := s.c.call(http.MethodPost, path, data)
	if err != nil {
		return err
	}

	s.printRows(r)

	return nil
}

// printRows prints NDJSON rows: a table on a terminal, pretty JSON after
// \x, the NDJSON itself in a pipe or after \json.
func (s *shell) printRows(r reply) {
	body := bytes.TrimSpace(r.Body)

	switch {
	case !s.tty || s.mode == "ndjson":
		if len(body) > 0 {
			_, _ = s.out.Write(append(body, '\n'))
		}
	case s.mode == "json":
		for _, line := range bytes.Split(body, []byte("\n")) {
			s.printValue(line)
		}

		s.println(queryFootnote(len(bytes.Split(body, []byte("\n"))), r))
	default:
		printRows(s.out, r)
	}
}

// printValue prints one JSON value: pretty on a terminal, one line else.
func (s *shell) printValue(raw []byte) {
	var buf bytes.Buffer

	raw = bytes.TrimSpace(raw)

	if len(raw) == 0 {
		return
	}

	err := json.Compact(&buf, raw)

	if s.tty && s.mode != "ndjson" {
		buf.Reset()

		err = json.Indent(&buf, raw, "", "  ")
	}

	if err != nil {
		buf.Reset()
		buf.Write(raw)
	}

	buf.WriteByte('\n')
	_, _ = s.out.Write(buf.Bytes())
}

func (s *shell) postValue(path string, body any) error {
	data, ok := body.([]byte)

	if !ok {
		var err error

		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}

	r, err := s.c.call(http.MethodPost, path, data)
	if err != nil {
		return err
	}

	s.printValue(r.Body)

	return nil
}

func (s *shell) count(args []shellToken) error {
	coll, rest, err := collArg("count", args)
	if err != nil {
		return err
	}

	q, rest, err := jsonArg("the query", rest, '{')
	if err != nil {
		return err
	}

	if _, err := words("count", rest); err != nil {
		return err
	}

	body := map[string]any{}

	if q != nil {
		body["query"] = q
	}

	return s.countCall(collPath(coll)+"/_count", body)
}

// countCall prints a count: the number on a terminal, else the JSON.
func (s *shell) countCall(path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}

	r, err := s.c.call(http.MethodPost, path, data)
	if err != nil {
		return err
	}

	var n struct {
		Count *int64 `json:"count"`
	}

	if s.tty && s.mode == "table" && json.Unmarshal(r.Body, &n) == nil && n.Count != nil {
		s.println(tui.Thousands(*n.Count))

		return nil
	}

	s.printValue(r.Body)

	return nil
}

func (s *shell) get(args []shellToken) error {
	coll, rest, err := collArg("get", args)
	if err != nil {
		return err
	}

	if len(rest) != 1 || rest[0].json {
		return errors.New("client: usage: get <coll> <_id>")
	}

	r, err := s.c.call(http.MethodGet, collPath(coll)+"/_doc/"+url.PathEscape(rest[0].text), nil)
	if err != nil {
		return err
	}

	s.printValue(r.Body)

	return nil
}

func (s *shell) insert(args []shellToken) error {
	coll, rest, err := collArg("insert", args)
	if err != nil {
		return err
	}

	if len(rest) != 1 || !rest[0].json {
		return errors.New("client: usage: insert <coll> {doc} | [docs]")
	}

	defer s.forget()

	if rest[0].text[0] == '[' {
		return s.postValue(collPath(coll)+"/_bulk", map[string]any{"docs": json.RawMessage(rest[0].text)})
	}

	return s.postValue(collPath(coll)+"/_doc", []byte(rest[0].text))
}

// emptyQuery tells whether q matches every document.
func emptyQuery(q json.RawMessage) bool {
	var buf bytes.Buffer

	return json.Compact(&buf, q) == nil && buf.String() == "{}"
}

func (s *shell) update(args []shellToken) error {
	coll, rest, err := collArg("update", args)
	if err != nil {
		return err
	}

	q, rest, err := jsonArg("the query", rest, '{')
	if err != nil {
		return err
	}

	u, rest, err := jsonArg("the update", rest, '{')
	if err != nil {
		return err
	}

	if q == nil || u == nil {
		return errors.New("client: usage: update <coll> <query> <update> [many] [upsert]")
	}

	flags, err := words("update", rest, "many", "upsert")
	if err != nil {
		return err
	}

	if flags["many"] {
		if err := s.confirm(fmt.Sprintf("This updates every match in %q. Type the collection name to confirm: ", coll), coll); err != nil {
			return err
		}
	}

	body := map[string]any{"query": q, "update": u}

	if flags["many"] {
		body["many"] = true
	}

	if flags["upsert"] {
		body["upsert"] = true
	}

	return s.postValue(collPath(coll)+"/_update_by_query", body)
}

func (s *shell) deleteDocs(args []shellToken) error {
	coll, rest, err := collArg("delete", args)
	if err != nil {
		return err
	}

	q, rest, err := jsonArg("the query", rest, '{')
	if err != nil {
		return err
	}

	if q == nil {
		return errors.New("client: usage: delete <coll> <query> [many]")
	}

	flags, err := words("delete", rest, "many")
	if err != nil {
		return err
	}

	if flags["many"] || emptyQuery(q) {
		if err := s.confirm(fmt.Sprintf("This deletes from %q. Type the collection name to confirm: ", coll), coll); err != nil {
			return err
		}
	}

	body := map[string]any{"query": q}

	if flags["many"] {
		body["many"] = true
	}

	return s.postValue(collPath(coll)+"/_delete_by_query", body)
}

func (s *shell) truncate(args []shellToken) error {
	coll, rest, err := collArg("truncate", args)
	if err != nil {
		return err
	}

	if len(rest) > 0 {
		return errors.New("client: usage: truncate <coll>")
	}

	if err := s.confirm(fmt.Sprintf("This removes every document of %q. Type the collection name to confirm: ", coll), coll); err != nil {
		return err
	}

	if _, err := s.c.call(http.MethodPost, collPath(coll)+"/_truncate?confirm="+url.QueryEscape(coll), nil); err != nil {
		return err
	}

	s.printf("%s: truncated\n", coll)

	return nil
}

// drop removes collections. A pattern ('logs-2025-*') lists its matches
// first; more than one collection asks for the count.
func (s *shell) drop(args []shellToken) error {
	if len(args) == 0 {
		return errors.New("client: usage: drop <coll|pattern> [more]")
	}

	var names []string

	pattern := false

	for _, a := range args {
		if a.json {
			return fmt.Errorf("client: column %d: drop takes names, not JSON", a.col)
		}

		if !strings.ContainsAny(a.text, "*?[") {
			names = append(names, a.text)

			continue
		}

		pattern = true

		all, err := s.fetchCollections()
		if err != nil {
			return err
		}

		for _, n := range all {
			if ok, _ := path.Match(a.text, n); ok {
				names = append(names, n)
			}
		}
	}

	if len(names) == 0 {
		return errors.New("client: no collection matches")
	}

	if len(names) == 1 && !pattern {
		err := s.confirm(fmt.Sprintf("This drops %q. Type the collection name to confirm: ", names[0]), names[0])
		if err != nil {
			return err
		}
	} else {
		s.printf("%d %s: %s\n", len(names), plural(len(names), "collection"), strings.Join(names, ", "))

		n := strconv.Itoa(len(names))

		if err := s.confirm("Type "+n+" to drop them: ", n); err != nil {
			return err
		}
	}

	defer s.forget()

	var first error

	for _, n := range names {
		_, err := s.c.call(http.MethodDelete, collPath(n)+"?confirm="+url.QueryEscape(n), nil)
		if err != nil {
			s.printf("%s: %s\n", n, shellErrorLine(err))

			if first == nil {
				first = err
			}

			continue
		}

		s.printf("%s: dropped\n", n)
	}

	return first
}

// confirm asks the user to type want. -yes skips it; with no terminal it
// fails, so a script never drops by mistake.
func (s *shell) confirm(prompt, want string) error {
	if s.yes {
		return nil
	}

	if s.ask == nil {
		return errors.New("client: this command asks for a confirm and there is no terminal: add -yes")
	}

	answer, err := s.ask(prompt)
	if err != nil {
		return fmt.Errorf("client: canceled: %w", err)
	}

	if strings.TrimSpace(answer) != want {
		return errors.New("client: canceled, the answer did not match; nothing was sent")
	}

	return nil
}

// watch prints the events of a collection until Ctrl-C. It never acks.
func (s *shell) watch(args []shellToken) error {
	coll, rest, err := collArg("watch", args)
	if err != nil {
		return err
	}

	q, rest, err := jsonArg("the query", rest, '{')
	if err != nil {
		return err
	}

	if _, err := words("watch", rest); err != nil {
		return err
	}

	body := map[string]any{"consumer": shellConsumer, "from": "now"}

	if q != nil {
		body["query"] = q
	}

	data, err := json.Marshal(body)
	if err != nil {
		return err
	}

	ctx, cancel := s.watchContext()

	defer cancel()

	rc, err := s.c.streamContext(ctx, http.MethodPost, collPath(coll)+"/_watch", data)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}

		return err
	}

	defer rc.Close()

	sc := bufio.NewScanner(rc)

	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)

	for sc.Scan() {
		line := sc.Bytes()

		if bytes.Contains(line, []byte(`"heartbeat":true`)) {
			continue
		}

		var ev struct {
			Error *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}

		if json.Unmarshal(line, &ev) == nil && ev.Error != nil {
			return &apiError{Code: ev.Error.Code, Message: ev.Error.Message}
		}

		_, _ = s.out.Write(append(bytes.Clone(line), '\n'))
	}

	if ctx.Err() != nil {
		return nil
	}

	return sc.Err()
}

func (s *shell) stats(args []shellToken) error {
	if len(args) > 1 || len(args) == 1 && args[0].json {
		return errors.New("client: usage: stats [coll]")
	}

	var rep statsReport

	if err := s.c.get("/_stats", &rep); err != nil {
		return err
	}

	rep.Source = s.shown

	if len(args) == 1 {
		var one []collectionStats

		for _, c := range rep.Collections {
			if c.Name == args[0].text {
				one = append(one, c)
			}
		}

		if len(one) == 0 {
			return fmt.Errorf("client: no collection %q", args[0].text)
		}

		rep.Collections = one
	}

	if !s.tty || s.mode != "table" {
		data, err := json.Marshal(rep)
		if err != nil {
			return err
		}

		s.printValue(data)

		return nil
	}

	printStats(s.out, rep)

	return nil
}

type shellDatabase struct {
	Name        string `json:"name"`
	Collections int    `json:"collections"`
}

func (s *shell) fetchDatabases() ([]shellDatabase, []byte, error) {
	r, err := s.c.call(http.MethodGet, "/_databases", nil)
	if err != nil {
		return nil, nil, err
	}

	var body struct {
		Databases []shellDatabase `json:"databases"`
	}

	if err := json.Unmarshal(r.Body, &body); err != nil {
		return nil, nil, err
	}

	s.dbs = nil

	for _, d := range body.Databases {
		s.dbs = append(s.dbs, d.Name)
	}

	return body.Databases, r.Body, nil
}

func (s *shell) listDatabases() error {
	dbs, raw, err := s.fetchDatabases()
	if err != nil {
		return err
	}

	if !s.tty || s.mode != "table" {
		s.printValue(raw)

		return nil
	}

	tb := tui.Table{Columns: []tui.Column{{Title: "name", Keep: true}, {Title: "collections", Align: tui.Right}}}

	for _, d := range dbs {
		tb.Rows = append(tb.Rows, []string{d.Name, strconv.Itoa(d.Collections)})
	}

	tb.Render(s.out, styleFor(s.out))

	return nil
}

func (s *shell) useDatabase(args []shellToken) error {
	if len(args) != 1 || args[0].json {
		return errors.New("client: usage: \\c <database>")
	}

	name := args[0].text

	if _, _, err := s.fetchDatabases(); err != nil {
		return err
	}

	if !contains(s.dbs, name) {
		return fmt.Errorf("client: no database %q; still on %q", name, s.database())
	}

	s.c.database = name

	if name == "default" {
		s.c.database = ""
	}

	if s.tty {
		s.println("database", name)
	}

	return nil
}

func (s *shell) fetchDefs() ([]catalog.Def, error) {
	var list struct {
		Collections []catalog.Def `json:"collections"`
	}

	if err := s.c.get("/_collections", &list); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(list.Collections))

	for _, d := range list.Collections {
		names = append(names, d.Name)
	}

	s.colls[s.database()] = names

	return list.Collections, nil
}

func (s *shell) fetchCollections() ([]string, error) {
	if _, err := s.fetchDefs(); err != nil {
		return nil, err
	}

	return s.colls[s.database()], nil
}

func (s *shell) listCollections(args []shellToken) error {
	if len(args) > 1 || len(args) == 1 && args[0].json {
		return errors.New("client: usage: \\dt [pattern]")
	}

	defs, err := s.fetchDefs()
	if err != nil {
		return err
	}

	if len(args) == 1 {
		var kept []catalog.Def

		for _, d := range defs {
			if ok, _ := path.Match(args[0].text, d.Name); ok {
				kept = append(kept, d)
			}
		}

		defs = kept
	}

	if s.tty && s.mode == "table" {
		printCollections(s.out, defs)

		return nil
	}

	for _, d := range defs {
		data, err := json.Marshal(d)
		if err != nil {
			return err
		}

		s.printValue(data)
	}

	return nil
}

func (s *shell) describe(args []shellToken) error {
	if len(args) != 1 || args[0].json {
		return errors.New("client: usage: \\d <coll>")
	}

	if s.tty && s.mode == "table" {
		return showCollection(s.c, args[0].text, false, s.out)
	}

	r, err := s.c.call(http.MethodGet, collPath(args[0].text), nil)
	if err != nil {
		return err
	}

	s.printValue(r.Body)

	return nil
}

func (s *shell) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(s.out, format, args...)
}

func (s *shell) println(args ...any) {
	_, _ = fmt.Fprintln(s.out, args...)
}

// forget drops the cached names of the current database.
func (s *shell) forget() {
	delete(s.colls, s.database())
}

// complete is the tab completion of x/term: a verb, then a collection name,
// or a database after \c.
func (s *shell) complete(line string, pos int, key rune) (string, int, bool) {
	if key != '\t' {
		return "", 0, false
	}

	head := line[:pos]
	fields := strings.Fields(head)

	if head == "" || strings.HasSuffix(head, " ") {
		fields = append(fields, "")
	}

	word := fields[len(fields)-1]

	var cands []string

	if s.sqlLine(head) {
		list, prefix, ok := s.completeSQL(fields)

		if !ok {
			return "", 0, false
		}

		for _, c := range list {
			cands = append(cands, prefix+c)
		}

		fields = []string{"", ""}
	}

	switch {
	case cands != nil:
	case len(fields) == 1:
		cands = shellVerbs
	case len(fields) == 2 && fields[0] == "\\c":
		if s.dbs == nil {
			_, _, _ = s.fetchDatabases()
		}

		cands = s.dbs
	case len(fields) == 2 && shellCollVerbs[fields[0]]:
		if _, ok := s.colls[s.database()]; !ok {
			_, _ = s.fetchCollections()
		}

		cands = s.colls[s.database()]
	default:
		return "", 0, false
	}

	var match []string

	for _, c := range cands {
		if strings.HasPrefix(c, word) {
			match = append(match, c)
		}
	}

	if len(match) == 0 {
		return "", 0, false
	}

	sort.Strings(match)

	done := commonPrefix(match)

	if len(match) == 1 {
		done += " "
	}

	if done == word {
		return "", 0, false
	}

	newHead := head[:len(head)-len(word)] + done

	return newHead + line[pos:], len(newHead), true
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}

	return word + "s"
}

func commonPrefix(list []string) string {
	p := list[0]

	for _, s := range list[1:] {
		for !strings.HasPrefix(s, p) {
			p = p[:len(p)-1]
		}
	}

	return p
}
