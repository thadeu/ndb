package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// The SQL mode of "ndb shell" (\sql). The shell translates a small SQL to
// the JSON of the routes of today and sends it. The daemon has no SQL: it
// gets the same requests as from find, count, aggregate, update, delete
// and insert.

// sqlPlan is one statement translated to one request.
type sqlPlan struct {
	method string
	path   string
	body   any

	// database is the database of "from <db>.<coll>"; "" is the session's.
	database string
	coll     string

	// kind is "rows" (_search, _aggregate), "count" or "value".
	kind string

	write bool

	// confirm is the question before a write; the answer is coll.
	confirm string
}

// sqlError is an error of the SQL text, at a column of the statement.
type sqlError struct {
	col int
	msg string
}

func (e *sqlError) Error() string {
	return fmt.Sprintf("sql: column %d: %s", e.col, e.msg)
}

type sqlTok struct {
	// kind is 'w' (word), 'n' (number), 's' ('string'), 'q' ("field"),
	// 'j' (a JSON value), 'p' (punctuation) or 0 (the end).
	kind byte
	text string
	col  int
}

// sqlUnsupported are the words of SQL that ndb does not have.
var sqlUnsupported = map[string]string{
	"join":     "join is not supported: ndb has no joins (use lookup in find)",
	"union":    "union is not supported",
	"having":   "having is not supported",
	"distinct": "distinct is not supported (use group by)",
	"as":       "as is not supported",
	"create":   "create is not supported (collections are made by the first write)",
	"alter":    "alter is not supported",
	"drop":     "drop is not supported in SQL mode (use \\sql to leave it, then drop)",
	"truncate": "truncate is not supported in SQL mode (use \\sql to leave it, then truncate)",
}

var (
	sqlDatabaseName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	sqlCollName     = regexp.MustCompile(`^[a-z0-9][a-z0-9_*-]{0,63}$`)
)

func isSQLWordStart(c byte) bool {
	return c == '_' || c == '*' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isSQLWordChar(c byte) bool {
	return isSQLWordStart(c) || c == '-' || c == '.' || (c >= '0' && c <= '9')
}

// lexSQL splits a statement into tokens.
func lexSQL(src string) ([]sqlTok, error) {
	var toks []sqlTok

	i := 0

	for i < len(src) {
		c := src[i]
		col := i + 1

		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '\'':
			s, end, err := sqlQuoted(src, i, '\'')
			if err != nil {
				return nil, err
			}

			toks = append(toks, sqlTok{kind: 's', text: s, col: col})
			i = end
		case c == '"':
			s, end, err := sqlQuoted(src, i, '"')
			if err != nil {
				return nil, err
			}

			toks = append(toks, sqlTok{kind: 'q', text: s, col: col})
			i = end
		case c == '{' || c == '[':
			end, err := jsonEnd(src, i)
			if err != nil {
				return nil, &sqlError{col: col, msg: err.Error()}
			}

			raw := src[i:end]

			if !json.Valid([]byte(raw)) {
				return nil, &sqlError{col: col, msg: "not a valid JSON value"}
			}

			toks = append(toks, sqlTok{kind: 'j', text: raw, col: col})
			i = end
		case isSQLWordChar(c) || (c == '-' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9'):
			end := i + 1

			for end < len(src) && isSQLWordChar(src[end]) {
				end++
			}

			word := src[i:end]
			kind := byte('w')

			if !isSQLWordStart(c) {
				kind = 'n'

				if !json.Valid([]byte(word)) {
					kind = 'w'
				}
			}

			toks = append(toks, sqlTok{kind: kind, text: word, col: col})
			i = end
		default:
			op := string(c)

			if i+1 < len(src) {
				two := src[i : i+2]

				if two == "<=" || two == ">=" || two == "!=" || two == "<>" {
					op = two
				}
			}

			if !strings.Contains("=<>!(),;", op[:1]) || op == "!" {
				return nil, &sqlError{col: col, msg: fmt.Sprintf("unexpected %q", op)}
			}

			toks = append(toks, sqlTok{kind: 'p', text: op, col: col})
			i += len(op)
		}
	}

	for len(toks) > 0 && toks[len(toks)-1].text == ";" && toks[len(toks)-1].kind == 'p' {
		toks = toks[:len(toks)-1]
	}

	return append(toks, sqlTok{col: len(src) + 1}), nil
}

// sqlQuoted reads a quoted text; two quotes are one quote.
func sqlQuoted(src string, start int, q byte) (string, int, error) {
	var b strings.Builder

	for i := start + 1; i < len(src); i++ {
		if src[i] != q {
			b.WriteByte(src[i])

			continue
		}

		if i+1 < len(src) && src[i+1] == q {
			b.WriteByte(q)
			i++

			continue
		}

		return b.String(), i + 1, nil
	}

	return "", 0, &sqlError{col: start + 1, msg: "the quote is not closed"}
}

// sqlDone tells whether a statement is complete: it ends with ; out of a
// quote, or with an empty line.
func sqlDone(text string) bool {
	if strings.TrimSpace(text) == "" || strings.HasSuffix(text, "\n\n") {
		return true
	}

	var quote, last byte

	for i := 0; i < len(text); i++ {
		c := text[i]

		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}

			last = c
		case c == '\'' || c == '"':
			quote, last = c, c
		case c != ' ' && c != '\t' && c != '\n' && c != '\r':
			last = c
		}
	}

	return quote == 0 && last == ';'
}

type sqlParser struct {
	toks []sqlTok
	i    int
}

func (p *sqlParser) peek() sqlTok {
	return p.toks[p.i]
}

func (p *sqlParser) next() sqlTok {
	t := p.toks[p.i]

	if t.kind != 0 {
		p.i++
	}

	return t
}

func (p *sqlParser) errAt(t sqlTok, format string, args ...any) error {
	return &sqlError{col: t.col, msg: fmt.Sprintf(format, args...)}
}

func isKw(t sqlTok, kw string) bool {
	return t.kind == 'w' && strings.EqualFold(t.text, kw)
}

// kw reads the keyword kw when it is next.
func (p *sqlParser) kw(kw string) bool {
	if isKw(p.peek(), kw) {
		p.i++

		return true
	}

	return false
}

func (p *sqlParser) expectKw(kw string) error {
	if p.kw(kw) {
		return nil
	}

	return p.want(kw)
}

func (p *sqlParser) punct(s string) bool {
	if t := p.peek(); t.kind == 'p' && t.text == s {
		p.i++

		return true
	}

	return false
}

func (p *sqlParser) expectPunct(s string) error {
	if p.punct(s) {
		return nil
	}

	return p.want(fmt.Sprintf("%q", s))
}

// want is the error of a missing part; a word of SQL that ndb does not
// have gets its own message.
func (p *sqlParser) want(what string) error {
	t := p.peek()

	if t.kind == 'w' {
		if msg, ok := sqlUnsupported[strings.ToLower(t.text)]; ok {
			return p.errAt(t, "%s", msg)
		}
	}

	if t.kind == 0 {
		return p.errAt(t, "want %s, got the end", what)
	}

	return p.errAt(t, "want %s, got %q", what, t.text)
}

func (p *sqlParser) end() error {
	if p.peek().kind == 0 {
		return nil
	}

	return p.want("the end of the statement")
}

// parseSQL translates one statement.
func parseSQL(src string) (*sqlPlan, error) {
	toks, err := lexSQL(src)
	if err != nil {
		return nil, err
	}

	p := &sqlParser{toks: toks}
	t := p.peek()

	switch {
	case isKw(t, "select"):
		return p.selectStmt()
	case isKw(t, "update"):
		return p.updateStmt()
	case isKw(t, "delete"):
		return p.deleteStmt()
	case isKw(t, "insert"):
		return p.insertStmt()
	case t.kind == 0:
		return nil, p.errAt(t, "empty statement")
	}

	return nil, p.want("select, update, delete or insert")
}

// from reads "<coll>", "<pattern-*>" or "<db>.<coll>".
func (p *sqlParser) from(plan *sqlPlan) error {
	t := p.next()

	if t.kind != 'w' && t.kind != 'q' {
		p.i--

		return p.want("a collection name")
	}

	parts := strings.Split(t.text, ".")

	switch len(parts) {
	case 1:
		plan.coll = parts[0]
	case 2:
		plan.database, plan.coll = parts[0], parts[1]

		if !sqlDatabaseName.MatchString(plan.database) {
			return p.errAt(t, "%q is not a database name ([a-z0-9_-])", plan.database)
		}
	default:
		return p.errAt(t, "%q: a name is <collection> or <database>.<collection>", t.text)
	}

	if !sqlCollName.MatchString(plan.coll) {
		return p.errAt(t, "%q is not a collection name ([a-z0-9_-], * for a pattern)", plan.coll)
	}

	return nil
}

// field reads a field name: a word or a "quoted.field".
func (p *sqlParser) field() (string, error) {
	t := p.peek()

	if t.kind == 'q' || (t.kind == 'w' && t.text != "*" && !sqlReserved[strings.ToLower(t.text)]) {
		p.i++

		if p.peek().kind == 'p' && p.peek().text == "(" {
			return "", p.errAt(t, "functions are not supported here")
		}

		return t.text, nil
	}

	return "", p.want("a field name")
}

var sqlReserved = map[string]bool{
	"select": true, "from": true, "where": true, "group": true, "by": true, "order": true, "limit": true,
	"offset": true, "and": true, "or": true, "not": true, "in": true, "between": true, "like": true,
	"ilike": true, "is": true, "null": true, "asc": true, "desc": true, "set": true, "values": true,
	"into": true, "update": true, "delete": true, "insert": true, "join": true, "union": true,
	"having": true, "distinct": true, "as": true, "on": true, "true": true, "false": true,
}

// value reads a literal: a number, a 'string', true, false, null or JSON.
func (p *sqlParser) value() (any, error) {
	t := p.next()

	switch {
	case t.kind == 'n':
		return json.Number(t.text), nil
	case t.kind == 's':
		return t.text, nil
	case t.kind == 'j':
		return json.RawMessage(t.text), nil
	case isKw(t, "true"):
		return true, nil
	case isKw(t, "false"):
		return false, nil
	case isKw(t, "null"):
		return nil, nil
	case t.kind == 'p' && t.text == "(" && isKw(p.peek(), "select"):
		return nil, p.errAt(t, "subqueries are not supported")
	}

	p.i--

	if t.kind == 'w' && !sqlReserved[strings.ToLower(t.text)] {
		return nil, p.errAt(t, "want a value, got the field %q (compare a field with a value)", t.text)
	}

	return nil, p.want("a value")
}

// sqlAgg is count(*), sum(f), avg(f), min(f) or max(f).
type sqlAgg struct {
	fn, field, name string
}

func (a sqlAgg) json() any {
	if a.fn == "count" {
		return map[string]any{"$count": map[string]any{}}
	}

	return map[string]any{"$" + a.fn: "$" + a.field}
}

// agg reads an aggregate call when one is next.
func (p *sqlParser) agg() (*sqlAgg, bool, error) {
	t := p.peek()

	if t.kind != 'w' || p.toks[p.i+1].kind != 'p' || p.toks[p.i+1].text != "(" {
		return nil, false, nil
	}

	fn := strings.ToLower(t.text)

	if fn != "count" && fn != "sum" && fn != "avg" && fn != "min" && fn != "max" {
		return nil, true, p.errAt(t, "the function %s is not supported (count(*), sum, avg, min, max)", t.text)
	}

	p.i += 2

	a := &sqlAgg{fn: fn}

	if fn == "count" {
		if s := p.next(); s.text != "*" {
			return nil, true, p.errAt(s, "only count(*) is supported")
		}

		a.name = "count"
	} else {
		f, err := p.field()
		if err != nil {
			return nil, true, err
		}

		a.field = f
		a.name = fn + "_" + strings.ReplaceAll(f, ".", "_")
	}

	return a, true, p.expectPunct(")")
}

type sqlOrder struct {
	key string
	dir int
}

func (p *sqlParser) selectStmt() (*sqlPlan, error) {
	p.next()

	if isKw(p.peek(), "distinct") {
		return nil, p.want("a field")
	}

	var (
		fields []string
		aggs   []sqlAgg
		star   bool
	)

	for {
		a, ok, err := p.agg()
		if err != nil {
			return nil, err
		}

		switch {
		case ok:
			aggs = append(aggs, *a)
		case p.peek().text == "*" && p.peek().kind == 'w':
			p.next()

			star = true
		default:
			f, err := p.field()
			if err != nil {
				return nil, err
			}

			fields = append(fields, f)
		}

		if isKw(p.peek(), "as") {
			return nil, p.want("from")
		}

		if !p.punct(",") {
			break
		}
	}

	plan := &sqlPlan{method: http.MethodPost, kind: "rows"}

	if err := p.expectKw("from"); err != nil {
		return nil, err
	}

	if err := p.from(plan); err != nil {
		return nil, err
	}

	query, err := p.where()
	if err != nil {
		return nil, err
	}

	var group []string

	if p.kw("group") {
		if err := p.expectKw("by"); err != nil {
			return nil, err
		}

		for {
			f, err := p.field()
			if err != nil {
				return nil, err
			}

			group = append(group, f)

			if !p.punct(",") {
				break
			}
		}
	}

	orders, err := p.orderBy(group, aggs)
	if err != nil {
		return nil, err
	}

	limit, skip, err := p.limits()
	if err != nil {
		return nil, err
	}

	if err := p.end(); err != nil {
		return nil, err
	}

	switch {
	case len(group) > 0:
		return plan, groupPlan(plan, query, fields, group, aggs, star, orders, limit, skip)
	case len(aggs) == 1 && aggs[0].fn == "count" && len(fields) == 0 && !star:
		if orders != nil || limit >= 0 || skip >= 0 {
			return nil, errors.New("sql: count(*) takes no order by, limit or offset")
		}

		plan.path, plan.kind = collPath(plan.coll)+"/_count", "count"
		plan.body = sqlBody(map[string]any{"query": query})

		return plan, nil
	case len(aggs) > 0:
		return nil, errors.New("sql: sum, avg, min, max and count with other fields need group by")
	}

	body := map[string]any{"query": query}

	if !star {
		body["fields"] = fields
	}

	if orders != nil {
		body["sort"] = orderedSort(orders)
	}

	if limit >= 0 {
		body["limit"] = limit
	}

	if skip >= 0 {
		body["skip"] = skip
	}

	plan.path, plan.body = collPath(plan.coll)+"/_search", sqlBody(body)

	return plan, nil
}

// sqlBody drops a nil query.
func sqlBody(body map[string]any) map[string]any {
	if q, ok := body["query"]; ok && q == nil {
		delete(body, "query")
	}

	return body
}

func groupPlan(plan *sqlPlan, query any, fields, group []string, aggs []sqlAgg, star bool, orders []sqlOrder, limit, skip int) error {
	if star {
		return errors.New("sql: select * does not go with group by: name the group fields and the aggregates")
	}

	for _, f := range fields {
		if !contains(group, f) {
			return fmt.Errorf("sql: %s is in select but not in group by", f)
		}
	}

	var id any = "$" + group[0]

	if len(group) > 1 {
		keys := make([]sqlKV, 0, len(group))

		for _, g := range group {
			keys = append(keys, sqlKV{g, "$" + g})
		}

		id = orderedObject(keys)
	}

	stage := []sqlKV{{"_id", id}}

	for _, a := range aggs {
		stage = append(stage, sqlKV{a.name, a.json()})
	}

	var pipeline []any

	if query != nil {
		pipeline = append(pipeline, map[string]any{"$match": query})
	}

	pipeline = append(pipeline, map[string]any{"$group": orderedObject(stage)})

	if orders != nil {
		pipeline = append(pipeline, map[string]any{"$sort": orderedSort(orders)})
	}

	if skip >= 0 {
		pipeline = append(pipeline, map[string]any{"$skip": skip})
	}

	if limit >= 0 {
		pipeline = append(pipeline, map[string]any{"$limit": limit})
	}

	plan.path = collPath(plan.coll) + "/_aggregate"
	plan.body = map[string]any{"pipeline": pipeline}

	return nil
}

// orderBy reads "order by a desc, b". After group by, a group field sorts
// on _id and an aggregate on its name.
func (p *sqlParser) orderBy(group []string, aggs []sqlAgg) ([]sqlOrder, error) {
	if !p.kw("order") {
		return nil, nil
	}

	if err := p.expectKw("by"); err != nil {
		return nil, err
	}

	var out []sqlOrder

	for {
		start := p.peek()

		a, ok, err := p.agg()
		if err != nil {
			return nil, err
		}

		var key string

		if ok {
			key = a.name
		} else if key, err = p.field(); err != nil {
			return nil, err
		}

		if len(group) > 0 {
			switch {
			case len(group) == 1 && key == group[0]:
				key = "_id"
			case contains(group, key):
				key = "_id." + key
			case !hasAgg(aggs, key):
				return nil, p.errAt(start, "after group by, order by takes a group field or an aggregate of the select")
			}
		}

		dir := 1

		if p.kw("desc") {
			dir = -1
		} else {
			p.kw("asc")
		}

		out = append(out, sqlOrder{key, dir})

		if !p.punct(",") {
			return out, nil
		}
	}
}

func hasAgg(aggs []sqlAgg, name string) bool {
	for _, a := range aggs {
		if a.name == name {
			return true
		}
	}

	return false
}

// limits reads "limit n" and "offset m"; -1 is none.
func (p *sqlParser) limits() (int, int, error) {
	limit, skip := -1, -1

	for _, kw := range []string{"limit", "offset"} {
		if !p.kw(kw) {
			continue
		}

		t := p.next()

		n, err := strconv.Atoi(t.text)

		if err != nil || t.kind != 'n' || n < 0 {
			return 0, 0, p.errAt(t, "%s wants a number", kw)
		}

		if kw == "limit" {
			limit = n
		} else {
			skip = n
		}
	}

	return limit, skip, nil
}

// where reads an optional where clause; nil is no filter.
func (p *sqlParser) where() (any, error) {
	if !p.kw("where") {
		return nil, nil
	}

	return p.orExpr()
}

func (p *sqlParser) orExpr() (any, error) {
	return p.chain("or", "$or", p.andExpr)
}

func (p *sqlParser) andExpr() (any, error) {
	return p.chain("and", "$and", p.notExpr)
}

func (p *sqlParser) chain(kw, op string, sub func() (any, error)) (any, error) {
	first, err := sub()
	if err != nil {
		return nil, err
	}

	list := []any{first}

	for p.kw(kw) {
		next, err := sub()
		if err != nil {
			return nil, err
		}

		list = append(list, next)
	}

	if len(list) == 1 {
		return first, nil
	}

	return map[string]any{op: list}, nil
}

func (p *sqlParser) notExpr() (any, error) {
	if p.kw("not") {
		f, err := p.notExpr()
		if err != nil {
			return nil, err
		}

		return map[string]any{"$not": f}, nil
	}

	if p.punct("(") {
		if isKw(p.peek(), "select") {
			return nil, p.errAt(p.peek(), "subqueries are not supported")
		}

		f, err := p.orExpr()
		if err != nil {
			return nil, err
		}

		return f, p.expectPunct(")")
	}

	return p.predicate()
}

var sqlCompare = map[string]string{"!=": "$ne", "<>": "$ne", "<": "$lt", "<=": "$lte", ">": "$gt", ">=": "$gte"}

// predicate reads "<field> <op> ...".
func (p *sqlParser) predicate() (any, error) {
	f, err := p.field()
	if err != nil {
		return nil, err
	}

	t := p.peek()

	if t.kind == 'p' {
		if t.text == "=" {
			p.next()

			v, err := p.value()

			return map[string]any{f: v}, err
		}

		if op, ok := sqlCompare[t.text]; ok {
			p.next()

			v, err := p.value()

			return map[string]any{f: map[string]any{op: v}}, err
		}
	}

	if p.kw("is") {
		exists := p.kw("not")

		if err := p.expectKw("null"); err != nil {
			return nil, err
		}

		return map[string]any{f: map[string]any{"$exists": exists}}, nil
	}

	not := p.kw("not")

	var cond any

	switch {
	case p.kw("in"):
		list, err := p.valueList()
		if err != nil {
			return nil, err
		}

		op := "$in"

		if not {
			op, not = "$nin", false
		}

		cond = map[string]any{op: list}
	case p.kw("between"):
		lo, err := p.value()
		if err != nil {
			return nil, err
		}

		if err := p.expectKw("and"); err != nil {
			return nil, err
		}

		hi, err := p.value()
		if err != nil {
			return nil, err
		}

		cond = map[string]any{"$gte": lo, "$lte": hi}
	case isKw(p.peek(), "like") || isKw(p.peek(), "ilike"):
		ci := isKw(p.next(), "ilike")
		pat := p.next()

		if pat.kind != 's' {
			return nil, p.errAt(pat, "like wants a 'string'")
		}

		re := map[string]any{"$regex": likeRegex(pat.text)}

		if ci {
			re["$options"] = "i"
		}

		cond = re
	default:
		return nil, p.want("an operator (=, !=, <, <=, >, >=, in, between, like, is null)")
	}

	if not {
		cond = map[string]any{"$not": cond}
	}

	return map[string]any{f: cond}, nil
}

func (p *sqlParser) valueList() ([]any, error) {
	if err := p.expectPunct("("); err != nil {
		return nil, err
	}

	if isKw(p.peek(), "select") {
		return nil, p.errAt(p.peek(), "subqueries are not supported")
	}

	var list []any

	for {
		v, err := p.value()
		if err != nil {
			return nil, err
		}

		list = append(list, v)

		if !p.punct(",") {
			return list, p.expectPunct(")")
		}
	}
}

// likeRegex turns a like pattern into an anchored regex: % is .*, _ is
// one character. A trailing % is left open, so "ab%" is "^ab" and an index
// can answer it.
func likeRegex(pat string) string {
	var b strings.Builder

	b.WriteByte('^')

	for _, r := range pat {
		switch r {
		case '%':
			b.WriteString(".*")
		case '_':
			b.WriteByte('.')
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}

	re := b.String()

	if strings.HasSuffix(re, ".*") {
		return strings.TrimSuffix(re, ".*")
	}

	return re + "$"
}

func (p *sqlParser) updateStmt() (*sqlPlan, error) {
	p.next()

	plan := &sqlPlan{method: http.MethodPost, kind: "value", write: true}

	if err := p.from(plan); err != nil {
		return nil, err
	}

	if err := p.expectKw("set"); err != nil {
		return nil, err
	}

	var set []sqlKV

	for {
		f, err := p.field()
		if err != nil {
			return nil, err
		}

		if err := p.expectPunct("="); err != nil {
			return nil, err
		}

		v, err := p.value()
		if err != nil {
			return nil, err
		}

		set = append(set, sqlKV{f, v})

		if !p.punct(",") {
			break
		}
	}

	query, err := p.where()
	if err != nil {
		return nil, err
	}

	if err := p.end(); err != nil {
		return nil, err
	}

	if query == nil {
		query = map[string]any{}
	}

	plan.path = collPath(plan.coll) + "/_update_by_query"
	plan.body = map[string]any{"query": query, "update": map[string]any{"$set": orderedObject(set)}, "many": true}
	plan.confirm = fmt.Sprintf("This updates every match in %q. Type the collection name to confirm: ", plan.coll)

	return plan, nil
}

func (p *sqlParser) deleteStmt() (*sqlPlan, error) {
	p.next()

	if err := p.expectKw("from"); err != nil {
		return nil, err
	}

	plan := &sqlPlan{method: http.MethodPost, kind: "value", write: true}

	if err := p.from(plan); err != nil {
		return nil, err
	}

	query, err := p.where()
	if err != nil {
		return nil, err
	}

	if err := p.end(); err != nil {
		return nil, err
	}

	if query == nil {
		query = map[string]any{}
	}

	plan.path = collPath(plan.coll) + "/_delete_by_query"
	plan.body = map[string]any{"query": query, "many": true}
	plan.confirm = fmt.Sprintf("This deletes every match in %q. Type the collection name to confirm: ", plan.coll)

	return plan, nil
}

func (p *sqlParser) insertStmt() (*sqlPlan, error) {
	p.next()

	if err := p.expectKw("into"); err != nil {
		return nil, err
	}

	plan := &sqlPlan{method: http.MethodPost, kind: "value", write: true}

	if err := p.from(plan); err != nil {
		return nil, err
	}

	if err := p.expectPunct("("); err != nil {
		return nil, err
	}

	var cols []string

	for {
		f, err := p.field()
		if err != nil {
			return nil, err
		}

		cols = append(cols, f)

		if !p.punct(",") {
			break
		}
	}

	if err := p.expectPunct(")"); err != nil {
		return nil, err
	}

	if err := p.expectKw("values"); err != nil {
		return nil, err
	}

	var docs []json.RawMessage

	for {
		start := p.peek()

		row, err := p.valueList()
		if err != nil {
			return nil, err
		}

		if len(row) != len(cols) {
			return nil, p.errAt(start, "%d values for %d fields", len(row), len(cols))
		}

		kv := make([]sqlKV, len(cols))

		for i := range cols {
			kv[i] = sqlKV{cols[i], row[i]}
		}

		docs = append(docs, orderedObject(kv))

		if !p.punct(",") {
			break
		}
	}

	if err := p.end(); err != nil {
		return nil, err
	}

	if len(docs) == 1 {
		plan.path, plan.body = collPath(plan.coll)+"/_doc", docs[0]

		return plan, nil
	}

	plan.path, plan.body = collPath(plan.coll)+"/_bulk", map[string]any{"docs": docs}

	return plan, nil
}

type sqlKV struct {
	key string
	val any
}

// orderedObject is a JSON object that keeps the order of its keys.
func orderedObject(kv []sqlKV) json.RawMessage {
	var b bytes.Buffer

	b.WriteByte('{')

	for i, e := range kv {
		if i > 0 {
			b.WriteByte(',')
		}

		k, _ := json.Marshal(e.key)
		v, _ := json.Marshal(e.val)

		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}

	b.WriteByte('}')

	return b.Bytes()
}

func orderedSort(orders []sqlOrder) json.RawMessage {
	kv := make([]sqlKV, len(orders))

	for i, o := range orders {
		kv[i] = sqlKV{o.key, o.dir}
	}

	return orderedObject(kv)
}
