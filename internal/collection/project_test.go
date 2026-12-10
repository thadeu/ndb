package collection

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/thadeu/ndb/internal/query"
)

const projectDoc = `{"_id":"t1:inbound:default","version":"2026-12-10T17:02:25.000Z","deleted":false,"tenant":{"tenant_id":1,"status":"active","number":"15550100","prompt":"Welcome","balance":12.5,"short_code":true,"blocked_areas":[11,21],"blocklist":["15550199"],"menus":[{"app_id":1,"number":1,"name":"Sales","agents":[{"agent_id":10}]},{"app_id":2,"number":2,"name":"Help","targets":[{"type":"AgentGroup","app_id":7}]}],"schedules":[{"weekday":1,"start":"08:00","end":"18:00"}],"agents":[{"app_id":10,"name":"Alex","extension":201,"user":{"email":"alex@example.com"}},{"app_id":11,"name":"Sam","extension":202,"user":null}],"agent_groups":[{"app_id":7,"name":"Help","agent_ids":[10,11]}],"callbacks":[]}}`

func TestProjectUseCases(t *testing.T) {
	cases := []struct {
		name   string
		fields []string
		want   string
	}{
		{
			"inclusion keeps the bytes of each value, in the order of the document",
			[]string{"version", "deleted", "tenant.tenant_id", "tenant.status", "tenant.menus", "tenant.schedules", "tenant.blocklist", "tenant.missing_key"},
			`{"version":"2026-12-10T17:02:25.000Z","deleted":false,"tenant":{"tenant_id":1,"status":"active","blocklist":["15550199"],"menus":[{"app_id":1,"number":1,"name":"Sales","agents":[{"agent_id":10}]},{"app_id":2,"number":2,"name":"Help","targets":[{"type":"AgentGroup","app_id":7}]}],"schedules":[{"weekday":1,"start":"08:00","end":"18:00"}]}}`,
		},
		{
			"exclusion removes the two large keys",
			[]string{"-tenant.agents", "-tenant.agent_groups"},
			strings.Replace(projectDoc, `"agents":[{"app_id":10,"name":"Alex","extension":201,"user":{"email":"alex@example.com"}},{"app_id":11,"name":"Sam","extension":202,"user":null}],"agent_groups":[{"app_id":7,"name":"Help","agent_ids":[10,11]}],`, "", 1),
		},
		{"exclusion of a top-level key", []string{"-tenant"}, `{"_id":"t1:inbound:default","version":"2026-12-10T17:02:25.000Z","deleted":false}`},
		{"exclusion of a missing path", []string{"-tenant.nothing"}, projectDoc},
		{"a path through an array is left out", []string{"tenant.menus.name"}, `{"tenant":{}}`},
		{"exclusion through an array changes nothing", []string{"-tenant.menus.name"}, projectDoc},
		{"empty values are values", []string{"tenant.callbacks"}, `{"tenant":{"callbacks":[]}}`},
		{"_id in an exclusion", []string{"_id", "-tenant"}, `{"_id":"t1:inbound:default","version":"2026-12-10T17:02:25.000Z","deleted":false}`},
		{"the whole value wins over its parts", []string{"tenant.schedules", "tenant"}, `{"tenant":` + projectDoc[strings.Index(projectDoc, `{"tenant_id"`):len(projectDoc)-1] + "}"},
		{"exclusion of the last key", []string{"-tenant.callbacks"}, strings.Replace(projectDoc, `,"callbacks":[]`, "", 1)},
		{"exclusion of the first key", []string{"-_id"}, strings.Replace(projectDoc, `"_id":"t1:inbound:default",`, "", 1)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := string(newProjector(tc.fields).apply(json.RawMessage(projectDoc)))

			if got != tc.want {
				t.Fatalf("got  %s\nwant %s", got, tc.want)
			}

			if !json.Valid([]byte(got)) {
				t.Fatalf("not valid JSON: %s", got)
			}
		})
	}
}

func TestProjectKeepsEscapes(t *testing.T) {
	doc := `{"name":"Caf\u00e9 \"quoted\"","k\"ey":{"a\\":1,"b":"x\\"},"z":2}`

	if got := string(newProjector([]string{"name", "k\"ey.a\\"}).apply(json.RawMessage(doc))); got != `{"name":"Caf\u00e9 \"quoted\"","k\"ey":{"a\\":1}}` {
		t.Fatalf("got %s", got)
	}

	if got := string(newProjector([]string{"-k\"ey.b"}).apply(json.RawMessage(doc))); got != `{"name":"Caf\u00e9 \"quoted\"","k\"ey":{"a\\":1},"z":2}` {
		t.Fatalf("got %s", got)
	}
}

func TestProjectWithVersion(t *testing.T) {
	for _, fields := range [][]string{{"version"}, {"-tenant"}} {
		got := string(withVersion(newProjector(fields).apply(json.RawMessage(projectDoc)), 7))

		if !strings.HasPrefix(got, `{"_v":7,`) || strings.Count(got, `"_v"`) != 1 {
			t.Fatalf("%v: %s", fields, got)
		}
	}
}

func TestProjectLeavesABadDocAsItIs(t *testing.T) {
	for _, doc := range []string{`[1,2]`, `{"a":`, `{"a" 1}`, `{"a":"x}`, `{"a":{"b":1}`} {
		if got := string(newProjector([]string{"a.b"}).apply(json.RawMessage(doc))); got != doc {
			t.Fatalf("%s: got %s", doc, got)
		}
	}
}

// TestProjectEqualsTheOldCode compares the projector with the old project
// on random documents and random inclusion fields, after a decode of both
// (the old code sorted the keys).
func TestProjectEqualsTheOldCode(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	keys := []string{"a", "b", "c", "d"}

	var gen func(depth int) any

	gen = func(depth int) any {
		switch n := r.IntN(7); {
		case n == 0 && depth < 4:
			m := map[string]any{}

			for _, k := range keys {
				if r.IntN(2) == 0 {
					m[k] = gen(depth + 1)
				}
			}

			return m
		case n == 1 && depth < 4:
			return []any{gen(depth + 1), gen(depth + 1)}
		case n == 2:
			return nil
		case n == 3:
			return r.IntN(2) == 0
		case n == 4:
			return r.Float64() * 1e6
		}

		return fmt.Sprintf("s%d <&> \"q\"", r.IntN(100))
	}

	path := func() string {
		parts := make([]string, 1+r.IntN(3))

		for i := range parts {
			parts[i] = keys[r.IntN(len(keys))]
		}

		return strings.Join(parts, ".")
	}

	for range 5000 {
		m := map[string]any{"_id": "x"}

		for _, k := range keys {
			m[k] = gen(0)
		}

		doc, _ := json.Marshal(m)
		fields := make([]string, 1+r.IntN(4))

		for i := range fields {
			fields[i] = path()
		}

		var want, got any

		_ = json.Unmarshal(oldProject(fields, doc), &want)

		if err := json.Unmarshal(newProjector(fields).apply(doc), &got); err != nil {
			t.Fatalf("%v on %s: %v", fields, doc, err)
		}

		if !reflect.DeepEqual(want, got) {
			t.Fatalf("%v on %s:\nold %v\nnew %v", fields, doc, want, got)
		}
	}
}

// oldProject is the projection before the projector (a decode to a map, then Marshal): the reference of the equality test. It keeps the listed dot paths of doc (objects only, not arrays).
func oldProject(fields []string, doc json.RawMessage) json.RawMessage {
	if len(fields) == 0 {
		return doc
	}

	src, err := query.Decode(doc)
	if err != nil {
		return doc
	}

	out := map[string]any{}

	for _, f := range fields {
		oldCopyPath(out, src, strings.Split(f, "."))
	}

	b, err := json.Marshal(out)
	if err != nil {
		return doc
	}

	return b
}

func oldCopyPath(dst, src map[string]any, parts []string) {
	v, ok := src[parts[0]]
	if !ok {
		return
	}

	if len(parts) == 1 {
		dst[parts[0]] = v

		return
	}

	sub, ok := v.(map[string]any)
	if !ok {
		return
	}

	child, _ := dst[parts[0]].(map[string]any)

	if child == nil {
		child = map[string]any{}
		dst[parts[0]] = child
	}

	oldCopyPath(child, sub, parts[1:])
}
