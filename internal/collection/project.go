package collection

import (
	"bytes"
	"encoding/json"
	"strings"
)

// A projector keeps or removes the dot paths of fields in each document,
// on the stored bytes: it walks the JSON once, copies the bytes of each
// kept value and skips the others without a decode. Only the objects on a
// path are opened (objects only, not arrays).
//
// A field that starts with - removes its path and keeps the rest
// (exclusion). query.Parse refuses a mix of the two forms, except _id:
// "_id" in an exclusion and "-_id" in an inclusion change nothing.
type projector struct {
	root    *pathNode
	exclude bool
}

type pathNode struct {
	kids map[string]*pathNode
	leaf bool
}

// newProjector builds the projector of fields; nil when there are none.
func newProjector(fields []string) *projector {
	if len(fields) == 0 {
		return nil
	}

	p := &projector{root: &pathNode{}}

	var keep, drop bool

	for _, f := range fields {
		switch {
		case strings.HasPrefix(f, "-"):
			drop = true
		case f != "_id":
			keep = true
		}
	}

	p.exclude = drop && !keep

	for _, f := range fields {
		minus := strings.HasPrefix(f, "-")

		if minus != p.exclude {
			continue
		}

		p.root.add(strings.Split(strings.TrimPrefix(f, "-"), "."))
	}

	return p
}

// add puts a path in the tree. A whole value wins over its parts: "a"
// and "a.b" keep (or remove) all of a.
func (n *pathNode) add(parts []string) {
	for _, part := range parts {
		if n.leaf {
			return
		}

		if n.kids == nil {
			n.kids = map[string]*pathNode{}
		}

		kid := n.kids[part]

		if kid == nil {
			kid = &pathNode{}
			n.kids[part] = kid
		}

		n = kid
	}

	n.leaf = true
	n.kids = nil
}

// apply gives the projected doc. A doc that does not scan comes back as
// it is.
func (p *projector) apply(doc json.RawMessage) json.RawMessage {
	if p == nil {
		return doc
	}

	i := skipWS(doc, 0)

	if i >= len(doc) || doc[i] != '{' {
		return doc
	}

	size := 256

	if p.exclude {
		size = len(doc)
	}

	out, _, ok := p.object(doc, i, p.root, make([]byte, 0, size), true)

	if !ok {
		return doc
	}

	return out
}

// object writes the object at b[i] (a '{') to out, with the paths of n
// kept or removed. It gives the index after the object. At the top (root)
// an inclusion stops when it has every key it wants.
func (p *projector) object(b []byte, i int, n *pathNode, out []byte, root bool) ([]byte, int, bool) {
	out = append(out, '{')
	i = skipWS(b, i+1)
	first := true
	found := 0

	if i < len(b) && b[i] == '}' {
		return append(out, '}'), i + 1, true
	}

	for i < len(b) {
		if b[i] != '"' {
			return nil, 0, false
		}

		ks := i
		i = skipString(b, i)

		if i < 0 {
			return nil, 0, false
		}

		ke := i
		kid := n.kid(b[ks:ke])

		i = skipWS(b, i)

		if i >= len(b) || b[i] != ':' {
			return nil, 0, false
		}

		vs := skipWS(b, i+1)

		if vs >= len(b) {
			return nil, 0, false
		}

		var ok bool

		switch p.step(kid, b[vs]) {
		case stepOpen:
			out = member(out, b[ks:ke], &first)
			out, i, ok = p.object(b, vs, kid, out, false)
		case stepCopy:
			i = skipValue(b, vs)
			ok = i > 0
			out = member(out, b[ks:ke], &first)
			out = append(out, b[vs:max(i, vs)]...)
		default:
			i = skipValue(b, vs)
			ok = i > 0
		}

		if !ok {
			return nil, 0, false
		}

		if kid != nil && !p.exclude {
			found++
		}

		i = skipWS(b, i)

		if i >= len(b) {
			return nil, 0, false
		}

		if b[i] == '}' {
			return append(out, '}'), i + 1, true
		}

		if b[i] != ',' {
			return nil, 0, false
		}

		i = skipWS(b, i+1)

		if root && !p.exclude && found == len(n.kids) {
			return append(out, '}'), len(b), true
		}
	}

	return nil, 0, false
}

const (
	stepSkip = iota
	stepCopy
	stepOpen
)

// step is what to do with a value: open it (an object with paths inside),
// copy its bytes, or skip it. kid is the node of its key, nil when no path
// names it; first is the first byte of the value.
func (p *projector) step(kid *pathNode, first byte) int {
	switch {
	case kid != nil && !kid.leaf && first == '{':
		return stepOpen
	case kid == nil:
		if p.exclude {
			return stepCopy
		}

		return stepSkip
	case kid.leaf:
		if p.exclude {
			return stepSkip
		}

		return stepCopy
	case p.exclude:
		return stepCopy
	}

	return stepSkip
}

// member writes the separator and the key of the next member.
func member(out, key []byte, first *bool) []byte {
	if !*first {
		out = append(out, ',')
	}

	*first = false
	out = append(out, key...)

	return append(out, ':')
}

// kid finds the node of the quoted key (escapes decoded).
func (n *pathNode) kid(quoted []byte) *pathNode {
	if n.kids == nil {
		return nil
	}

	raw := quoted[1 : len(quoted)-1]

	if bytes.IndexByte(raw, '\\') < 0 {
		return n.kids[string(raw)]
	}

	var key string

	if json.Unmarshal(quoted, &key) != nil {
		return nil
	}

	return n.kids[key]
}

func skipWS(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}

	return i
}

// skipString gives the index after the string at b[i] (a '"'), or -1.
func skipString(b []byte, i int) int {
	i++

	for {
		j := bytes.IndexByte(b[i:], '"')

		if j < 0 {
			return -1
		}

		i += j

		k := i - 1

		for b[k] == '\\' {
			k--
		}

		if (i-1-k)%2 == 0 {
			return i + 1
		}

		i++
	}
}

// skipValue gives the index after the value at b[i], or -1.
func skipValue(b []byte, i int) int {
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0

		for i < len(b) {
			switch b[i] {
			case '"':
				i = skipString(b, i)

				if i < 0 {
					return -1
				}

				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--

				if depth == 0 {
					return i + 1
				}
			}

			i++
		}

		return -1
	}

	for i < len(b) {
		switch b[i] {
		case ',', '}', ']', ' ', '\t', '\n', '\r':
			return i
		}

		i++
	}

	return i
}
