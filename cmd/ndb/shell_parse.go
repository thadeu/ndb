package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// shellToken is one part of a shell line: a word (a verb, a name, a flag
// such as many) or a raw JSON value, sent as typed.
type shellToken struct {
	text string
	json bool

	// col is the 1-based column of the token in the line.
	col int
}

// shellOpen tells whether text has a { or [ that is not closed yet, so the
// command goes on on the next line. Only brackets and strings count.
func shellOpen(text string) bool {
	depth := 0
	inStr := false
	quote := byte(0)

	for i := 0; i < len(text); i++ {
		ch := text[i]

		if inStr {
			switch ch {
			case '\\':
				i++
			case quote:
				inStr = false
			}

			continue
		}

		switch {
		case ch == '"' || ch == '\'' && depth == 0:
			inStr, quote = true, ch
		case ch == '{' || ch == '[':
			depth++
		case ch == '}' || ch == ']':
			depth--
		}
	}

	return depth > 0
}

// splitShell splits one command into tokens. A JSON value starts with { or [
// and ends at its closing bracket; json.Valid checks it. A word may be in
// quotes ('logs-*' or "a b"). A ; at the end is ignored.
func splitShell(line string) ([]shellToken, error) {
	line = strings.TrimSpace(line)
	line = strings.TrimSpace(strings.TrimSuffix(line, ";"))

	var out []shellToken

	for i := 0; i < len(line); {
		ch := line[i]

		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++

			continue
		}

		start := i

		switch ch {
		case '{', '[':
			end, err := jsonEnd(line, i)
			if err != nil {
				return nil, err
			}

			raw := line[start:end]

			if err := checkJSON(raw, start); err != nil {
				return nil, err
			}

			out = append(out, shellToken{text: raw, json: true, col: start + 1})
			i = end
		case '\'', '"':
			end := strings.IndexByte(line[i+1:], ch)

			if end < 0 {
				return nil, fmt.Errorf("column %d: the quote is not closed", start+1)
			}

			out = append(out, shellToken{text: line[i+1 : i+1+end], col: start + 1})
			i += end + 2
		default:
			end := strings.IndexAny(line[i:], " \t\n\r")

			if end < 0 {
				end = len(line) - i
			}

			out = append(out, shellToken{text: line[i : i+end], col: start + 1})
			i += end
		}
	}

	return out, nil
}

// jsonEnd is the index after the bracket that closes the one at start.
func jsonEnd(line string, start int) (int, error) {
	depth := 0
	inStr := false

	for i := start; i < len(line); i++ {
		ch := line[i]

		if inStr {
			switch ch {
			case '\\':
				i++
			case '"':
				inStr = false
			}

			continue
		}

		switch ch {
		case '"':
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--

			if depth == 0 {
				return i + 1, nil
			}
		}
	}

	return 0, fmt.Errorf("column %d: the JSON value is not closed", start+1)
}

// checkJSON gives the column of the first error in raw, which starts at
// offset start of the line.
func checkJSON(raw string, start int) error {
	var v any

	err := json.Unmarshal([]byte(raw), &v)
	if err == nil {
		return nil
	}

	var se *json.SyntaxError

	if errors.As(err, &se) {
		return fmt.Errorf("column %d: invalid JSON: %s", start+int(se.Offset), se.Error())
	}

	return fmt.Errorf("column %d: invalid JSON: %w", start+1, err)
}
