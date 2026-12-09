package query

// Required are the fields that a document must have to match q: the paths
// of the top-level conditions that a document without the field does not
// satisfy, and neither does one with null or an empty array in it. A reader
// that knows that none of its documents has one of them has no match, and
// reads nothing. A condition under $or or $not gives no path.
func (q *Query) Required() []string {
	var out []string

	required(q.where, &out)

	return out
}

func required(n Node, out *[]string) {
	switch x := n.(type) {
	case andNode:
		for _, c := range x {
			required(c, out)
		}
	case *fieldNode:
		if x.needsField() {
			*out = append(*out, x.path)
		}
	}
}

// needsField tells if no document without a value in the field of f
// matches f: not one with no such key, and not one with null, an empty
// array or an empty object in it. These are the documents that a segment
// keeps no cell for. A condition that compares with an object or an array
// is never one: an object of nulls has no cell either.
func (f *fieldNode) needsField() bool {
	if comparesDeep(f.ops) {
		return false
	}

	for _, leaf := range []any{nil, []any{}, map[string]any{}} {
		if f.match(nested(f.parts, leaf)) {
			return false
		}
	}

	return !f.match(map[string]any{})
}

// comparesDeep tells if an operator of ops, or of its inner operators, has
// a value that is not a scalar.
func comparesDeep(ops []op) bool {
	for _, o := range ops {
		for _, v := range o.vals {
			if !v.Scalar() {
				return true
			}
		}

		if comparesDeep(o.sub) {
			return true
		}
	}

	return false
}

// nested is the document that has leaf at the path of parts.
func nested(parts []string, leaf any) map[string]any {
	doc := map[string]any{}
	at := doc

	for i, part := range parts {
		if i == len(parts)-1 {
			at[part] = leaf

			break
		}

		next := map[string]any{}
		at[part] = next
		at = next
	}

	return doc
}
