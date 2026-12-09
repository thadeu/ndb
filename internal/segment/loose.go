package segment

import (
	"encoding/json"
	"sort"
	"strings"
)

// loosePaths gathers, while a segment is encoded, the paths that its
// documents have and that are not columns (looseKey).
type loosePaths struct {
	columns map[string]bool
	paths   map[string]bool
}

func looseOf(columns []column) *loosePaths {
	l := &loosePaths{columns: make(map[string]bool, len(columns)), paths: map[string]bool{}}

	for _, c := range columns {
		l.columns[c.name] = true
	}

	return l
}

// add takes the cells and the bad paths of one document.
func (l *loosePaths) add(cells map[string]cell, bad []string) {
	for _, p := range bad {
		l.paths[p] = true
	}

	for p := range cells {
		if !l.columns[p] && !reserved[p] {
			l.paths[p] = true
		}
	}
}

func (l *loosePaths) text() string {
	paths := make([]string, 0, len(l.paths))

	for p := range l.paths {
		paths = append(paths, p)
	}

	sort.Strings(paths)

	out, _ := json.Marshal(paths)

	return string(out)
}

// readLoose reads the value of looseKey. ok is false for a value that is
// not a list: the segment then says nothing.
func readLoose(text string) (map[string]bool, bool) {
	var paths []string

	if json.Unmarshal([]byte(text), &paths) != nil {
		return nil, false
	}

	out := make(map[string]bool, len(paths))

	for _, p := range paths {
		out[p] = true
	}

	return out, true
}

// Lacks tells that no document of the segment has a value at path: every
// one has no such field, null in it, or an empty array. It is true when the
// segment records its loose paths (looseKey) and path is none of: a column,
// a loose path, the parent of one of them, or a path under a loose path or
// under a column that holds JSON or a list. False says nothing: a segment
// written before the record never lacks a path.
func (r *parquetReader) Lacks(path string) bool {
	if !r.looseKnown || reserved[path] {
		return false
	}

	for name, col := range r.columns {
		if name == path || strings.HasPrefix(name, path+".") {
			return false
		}

		if strings.HasPrefix(path, name+".") && (col.Type == "json" || strings.HasPrefix(col.Type, "list<")) {
			return false
		}
	}

	for p := range r.loose {
		if p == path || strings.HasPrefix(p, path+".") || strings.HasPrefix(path, p+".") {
			return false
		}
	}

	return true
}
