package main

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func sqlJSON(t *testing.T, v any) string {
	t.Helper()

	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func TestSQLTranslate(t *testing.T) {
	cases := []struct {
		sql, path, body string
	}{
		{"select * from calls", "/calls/_search", `{}`},
		{"SELECT call_id, status FROM calls;", "/calls/_search", `{"fields":["call_id","status"]}`},
		{"select * from calls where status = 'done' and at >= 'now-1d' order by at desc limit 5", "/calls/_search",
			`{"limit":5,"query":{"$and":[{"status":"done"},{"at":{"$gte":"now-1d"}}]},"sort":{"at":-1}}`},
		{"select * from calls order by b desc, a limit 10 offset 20", "/calls/_search", `{"limit":10,"skip":20,"sort":{"b":-1,"a":1}}`},
		{"select * from c where a != 1 and b <> 2 and c < 3 and d <= 4 and e > -5 and f >= 6.5", "/c/_search",
			`{"query":{"$and":[{"a":{"$ne":1}},{"b":{"$ne":2}},{"c":{"$lt":3}},{"d":{"$lte":4}},{"e":{"$gt":-5}},{"f":{"$gte":6.5}}]}}`},
		{"select * from c where s in ('open', 'busy') and n not in (1, 2)", "/c/_search", `{"query":{"$and":[{"s":{"$in":["open","busy"]}},{"n":{"$nin":[1,2]}}]}}`},
		{"select * from c where n between 1 and 9", "/c/_search", `{"query":{"n":{"$gte":1,"$lte":9}}}`},
		{"select * from c where n not between 1 and 9", "/c/_search", `{"query":{"n":{"$not":{"$gte":1,"$lte":9}}}}`},
		{"select * from c where name like 'ab%'", "/c/_search", `{"query":{"name":{"$regex":"^ab"}}}`},
		{"select * from c where name ilike '%a.b_c'", "/c/_search", `{"query":{"name":{"$options":"i","$regex":"^.*a\\.b.c$"}}}`},
		{"select * from c where name not like 'x%'", "/c/_search", `{"query":{"name":{"$not":{"$regex":"^x"}}}}`},
		{"select * from c where a is null or b is not null", "/c/_search", `{"query":{"$or":[{"a":{"$exists":false}},{"b":{"$exists":true}}]}}`},
		{"select * from c where a = 1 or b = 2 and not c = 3", "/c/_search", `{"query":{"$or":[{"a":1},{"$and":[{"b":2},{"$not":{"c":3}}]}]}}`},
		{"select * from c where (a = 1 or b = 2) and c = true", "/c/_search", `{"query":{"$and":[{"$or":[{"a":1},{"b":2}]},{"c":true}]}}`},
		{"select * from c where a = null and \"user.name\" = 'it''s' and tags = [\"x\"]", "/c/_search", `{"query":{"$and":[{"a":null},{"user.name":"it's"},{"tags":["x"]}]}}`},
		{"select count(*) from calls where status = 'open'", "/calls/_count", `{"query":{"status":"open"}}`},
		{"select count(*) from calls", "/calls/_count", `{}`},
		{"select status, count(*) from calls group by status", "/calls/_aggregate", `{"pipeline":[{"$group":{"_id":"$status","count":{"$count":{}}}}]}`},
		{"select status, count(*), avg(duration) from calls where at >= 'now-7d' group by status order by count(*) desc limit 3", "/calls/_aggregate",
			`{"pipeline":[{"$match":{"at":{"$gte":"now-7d"}}},{"$group":{"_id":"$status","count":{"$count":{}},"avg_duration":{"$avg":"$duration"}}},{"$sort":{"count":-1}},{"$limit":3}]}`},
		{"select a, b, sum(n) from c group by a, b order by a, sum_n desc offset 1", "/c/_aggregate",
			`{"pipeline":[{"$group":{"_id":{"a":"$a","b":"$b"},"sum_n":{"$sum":"$n"}}},{"$sort":{"_id.a":1,"sum_n":-1}},{"$skip":1}]}`},
		{"select * from logs-2026-*", "/logs-2026-%2A/_search", `{}`},
		{"update calls set status = 'done', n = 2 where id = 'a'", "/calls/_update_by_query", `{"many":true,"query":{"id":"a"},"update":{"$set":{"status":"done","n":2}}}`},
		{"update calls set a = 1", "/calls/_update_by_query", `{"many":true,"query":{},"update":{"$set":{"a":1}}}`},
		{"delete from calls where status = 'old'", "/calls/_delete_by_query", `{"many":true,"query":{"status":"old"}}`},
		{"delete from calls", "/calls/_delete_by_query", `{"many":true,"query":{}}`},
		{"insert into calls (a, b) values (1, 'x')", "/calls/_doc", `{"a":1,"b":"x"}`},
		{"insert into calls (b, a) values (1, 'x'), (2, 'y')", "/calls/_bulk", `{"docs":[{"b":1,"a":"x"},{"b":2,"a":"y"}]}`},
	}

	for _, tc := range cases {
		plan, err := parseSQL(tc.sql)
		if err != nil {
			t.Errorf("%s: %v", tc.sql, err)

			continue
		}

		if plan.path != tc.path || sqlJSON(t, plan.body) != tc.body {
			t.Errorf("%s:\n got %s %s\nwant %s %s", tc.sql, plan.path, sqlJSON(t, plan.body), tc.path, tc.body)
		}
	}
}

func TestSQLUnsupported(t *testing.T) {
	cases := []struct{ sql, want string }{
		{"select * from a join b on a.x = b.x", "column 17: join is not supported"},
		{"select * from a union select * from b", "union is not supported"},
		{"select distinct a from c", "distinct is not supported"},
		{"select a as b from c", "as is not supported"},
		{"select a, count(*) from c group by a having count(*) > 1", "having is not supported"},
		{"select * from c where a in (select a from d)", "subqueries are not supported"},
		{"select * from c where lower(a) = 'x'", "functions are not supported"},
		{"select * from c where a = b", "compare a field with a value"},
		{"select a + 1 from c", "unexpected \"+\""},
		{"select upper(a) from c", "the function upper is not supported"},
		{"select count(a) from c", "only count(*)"},
		{"select a, count(*) from c", "need group by"},
		{"select * from c group by a", "select * does not go with group by"},
		{"select b, count(*) from c group by a", "b is in select but not in group by"},
		{"select count(*) from c limit 1", "count(*) takes no order by"},
		{"create table x (a int)", "create is not supported"},
		{"drop table x", "drop is not supported in SQL mode"},
		{"select * from c where a = 'x", "the quote is not closed"},
		{"select * from c where", "want a field name, got the end"},
		{"select * from c limit x", "limit wants a number"},
		{"insert into c (a, b) values (1)", "1 values for 2 fields"},
		{"insert into c values (1)", "want \"(\""},
		{"", "empty statement"},
	}

	for _, tc := range cases {
		_, err := parseSQL(tc.sql)

		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err %v, want %q", tc.sql, err, tc.want)
		}
	}
}

func TestSQLFromDatabase(t *testing.T) {
	plan, err := parseSQL("select * from production.logs-2026-*")
	if err != nil {
		t.Fatal(err)
	}

	if plan.database != "production" || plan.coll != "logs-2026-*" {
		t.Fatalf("db %q coll %q", plan.database, plan.coll)
	}

	for _, bad := range []string{"select * from a.b.c", "select * from Bad.coll", "select * from db.Calls", "select * from .c", "select * from"} {
		if _, err := parseSQL(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}

	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	s.sql = true

	if err := s.exec("select * from production.calls where a = 1;"); err != nil {
		t.Fatal(err)
	}

	if err := s.exec("select * from calls;"); err != nil {
		t.Fatal(err)
	}

	reqs := f.requests()

	if got := reqs[0].Header.Get("Ndb-Database"); got != "production" || reqs[0].Path != "/calls/_search" {
		t.Fatalf("first: db %q path %s", got, reqs[0].Path)
	}

	if got := reqs[1].Header.Get("Ndb-Database"); got != "" || s.database() != "default" {
		t.Fatalf("the session database changed: header %q, session %s", got, s.database())
	}
}

func TestSQLDone(t *testing.T) {
	cases := map[string]bool{
		"select * from c\n":                  false,
		"select * from c;\n":                 true,
		"select * from c\nwhere a = 1 ;  \n": true,
		"select * from c where a = 'x;'\n":   false,
		"select * from c where a = 'x;';\n":  true,
		"select * from c\n\n":                true,
	}

	for text, want := range cases {
		if got := sqlDone(text); got != want {
			t.Errorf("%q: %v", text, got)
		}
	}
}

func TestShellSQLMode(t *testing.T) {
	f := newFakeDaemon(t)

	var out bytes.Buffer

	s := testShell(t, f, &out)

	if err := s.exec(`\sql`); err != nil || !s.sql || s.prompt() != "default (sql)> " {
		t.Fatalf("err %v, sql %v, prompt %q", err, s.sql, s.prompt())
	}

	if !s.incomplete("select * from c\n") || s.incomplete("select * from c;\n") || s.incomplete(`\dt`+"\n") {
		t.Fatal("incomplete")
	}

	if err := s.exec(`\dt`); err != nil {
		t.Fatalf("a meta command in sql mode: %v", err)
	}

	if err := s.exec("select count(*) from calls;"); err != nil {
		t.Fatal(err)
	}

	if err := s.exec(`\sql`); err != nil || s.sql {
		t.Fatalf("err %v, sql %v", err, s.sql)
	}

	reqs := f.requests()

	if len(reqs) != 2 || reqs[1].Path != "/calls/_count" {
		t.Fatalf("requests %+v", reqs)
	}
}

func TestShellExplainSendsNothing(t *testing.T) {
	f := newFakeDaemon(t)

	var out bytes.Buffer

	s := testShell(t, f, &out)

	if err := s.exec(`\explain select * from production.calls where s in ('a', 'b');`); err != nil {
		t.Fatal(err)
	}

	want := "POST /calls/_search · db production\n{\"query\":{\"s\":{\"$in\":[\"a\",\"b\"]}}}\n"

	if out.String() != want {
		t.Fatalf("out %q", out.String())
	}

	if err := s.exec(`\explain delete from calls`); err != nil {
		t.Fatal(err)
	}

	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d requests", n)
	}
}

func TestShellSQLWrites(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	s.sql = true

	for _, cmd := range []string{"update calls set a = 1 where b = 2;", "delete from calls where b = 2;", "delete from calls;"} {
		var prompts []string

		s.ask = answer(&prompts, "no")

		if err := s.exec(cmd); err == nil || len(prompts) != 1 || !strings.Contains(prompts[0], "every match") {
			t.Errorf("%s: err %v, prompts %q", cmd, err, prompts)
		}
	}

	s.ask = nil

	if err := s.exec("delete from calls;"); err == nil || !strings.Contains(err.Error(), "add -yes") {
		t.Fatalf("no terminal: %v", err)
	}

	if n := len(f.requests()); n != 0 {
		t.Fatalf("%d requests", n)
	}

	s.readOnly, s.yes = true, true

	for _, cmd := range []string{"update calls set a = 1;", "delete from calls;", "insert into calls (a) values (1);"} {
		if err := s.exec(cmd); err == nil || !strings.Contains(err.Error(), "-read-only") {
			t.Errorf("%s: err %v", cmd, err)
		}
	}

	if n := len(f.requests()); n != 0 {
		t.Fatalf("read-only sent %d requests", n)
	}

	s.readOnly = false

	if err := s.exec("update calls set a = 1 where b = 2;"); err != nil {
		t.Fatal(err)
	}

	if err := s.exec("insert into calls (a) values (1), (2);"); err != nil {
		t.Fatal(err)
	}

	reqs := f.requests()

	if reqs[0].Path != "/calls/_update_by_query" || reqs[1].Path != "/calls/_bulk" {
		t.Fatalf("requests %+v", reqs)
	}
}

func TestShellSQLScript(t *testing.T) {
	f := newFakeDaemon(t)

	var out, errOut bytes.Buffer

	err := shellMain([]string{f.srv.URL, "-sql", "-c", "select * from calls", "-c", "select count(*) from calls"}, strings.NewReader(""), &out, &errOut)
	if err != nil {
		t.Fatalf("%v: %s", err, errOut.String())
	}

	reqs := f.requests()

	if len(reqs) != 2 || reqs[0].Path != "/calls/_search" || reqs[1].Path != "/calls/_count" {
		t.Fatalf("requests %+v", reqs)
	}

	if !strings.Contains(out.String(), `{"count":1234}`) {
		t.Fatalf("out %q", out.String())
	}

	f.reset()

	src := "select *\nfrom calls\nwhere a = 1;\n\nselect * from calls\nlimit 1\n\n\\sql\ncount calls\n"

	if err := shellMain([]string{f.srv.URL, "-sql"}, strings.NewReader(src), &out, &errOut); err != nil {
		t.Fatalf("%v: %s", err, errOut.String())
	}

	if n := len(f.requests()); n != 3 {
		t.Fatalf("%d requests: %+v", n, f.requests())
	}

	errOut.Reset()

	err = shellMain([]string{f.srv.URL, "-sql", "-c", "select * from a join b"}, strings.NewReader(""), &out, &errOut)

	if err == nil || !strings.Contains(errOut.String(), "error: client: sql: column 17: join is not supported") {
		t.Fatalf("err %v, stderr %q", err, errOut.String())
	}
}

func TestShellSQLComplete(t *testing.T) {
	f := newFakeDaemon(t)
	s := testShell(t, f, io.Discard)

	s.sql = true

	line, _, ok := s.complete("select * from ca", 16, '\t')

	if !ok || line != "select * from calls " {
		t.Fatalf("got %q %v", line, ok)
	}

	line, _, ok = s.complete("select * from billion.ca", 24, '\t')

	if !ok || line != "select * from billion.calls " {
		t.Fatalf("got %q %v", line, ok)
	}

	if s.c.database != "" {
		t.Fatalf("the session database changed: %q", s.c.database)
	}
}
