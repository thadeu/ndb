package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

// sqlLine tells whether text is SQL: the shell is in SQL mode and the text
// is not a meta command (\l, \c, \q, ...).
func (s *shell) sqlLine(text string) bool {
	return s.sql && !strings.HasPrefix(strings.TrimSpace(text), "\\")
}

// incomplete tells whether text needs more lines: an open bracket, or a
// SQL statement with no ; and no empty line yet.
func (s *shell) incomplete(text string) bool {
	if s.sqlLine(text) {
		return !sqlDone(text)
	}

	return shellOpen(text)
}

func (s *shell) prompt() string {
	if s.sql {
		return s.database() + " (sql)> "
	}

	return s.database() + "> "
}

// toggleSQL is \sql.
func (s *shell) toggleSQL() {
	s.sql = !s.sql

	if s.sql {
		s.println("sql mode: on (end a statement with ; or an empty line; \\sql to leave)")

		return
	}

	s.println("sql mode: off")
}

// explain is \explain <sql>: the request, and nothing is sent.
func (s *shell) explain(src string) error {
	plan, err := parseSQL(src)
	if err != nil {
		return fmt.Errorf("client: %w", err)
	}

	body, err := json.Marshal(plan.body)
	if err != nil {
		return err
	}

	line := plan.method + " " + plan.path

	if plan.database != "" {
		line += " · db " + plan.database
	}

	s.println(line)
	s.println(string(body))

	return nil
}

// execSQL runs one SQL statement as one request.
func (s *shell) execSQL(src string) error {
	plan, err := parseSQL(src)
	if err != nil {
		return fmt.Errorf("client: %w", err)
	}

	if plan.write && s.readOnly {
		return fmt.Errorf("client: -read-only: %s is a write; nothing was sent", strings.Fields(src)[0])
	}

	if plan.confirm != "" {
		if err := s.confirm(plan.confirm, plan.coll); err != nil {
			return err
		}
	}

	if plan.database != "" {
		session := s.c
		one := *s.c
		one.database = plan.database
		s.c = &one

		defer func() { s.c = session }()
	}

	if plan.write {
		defer s.forget()
	}

	switch plan.kind {
	case "rows":
		return s.rowsCall(plan.path, plan.body.(map[string]any))
	case "count":
		return s.countCall(plan.path, plan.body)
	}

	return s.postValue(plan.path, plan.body)
}

// sqlCollWords are the words after which SQL takes a collection name.
var sqlCollWords = map[string]bool{"from": true, "into": true, "update": true}

// completeSQL gives the candidates of tab in SQL mode: the first words,
// then a collection after from, into and update ("<db>." gives the
// collections of that database).
func (s *shell) completeSQL(fields []string) ([]string, string, bool) {
	if len(fields) == 1 {
		return []string{"select", "update", "delete", "insert", "\\sql", "\\explain", "\\q"}, "", true
	}

	if !sqlCollWords[strings.ToLower(fields[len(fields)-2])] {
		return nil, "", false
	}

	word := fields[len(fields)-1]
	db, _, hasDB := strings.Cut(word, ".")

	if !hasDB {
		if _, ok := s.colls[s.database()]; !ok {
			_, _ = s.fetchCollections()
		}

		return s.colls[s.database()], "", true
	}

	session := s.c
	one := *s.c
	one.database = db
	s.c = &one

	defer func() { s.c = session }()

	if _, ok := s.colls[s.database()]; !ok {
		_, _ = s.fetchCollections()
	}

	return s.colls[s.database()], db + ".", true
}
