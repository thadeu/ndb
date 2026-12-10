package collection

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// benchDoc is a stored document of about 200 KB, shaped as the one of
// fields_bench_test.go.
func benchDoc() json.RawMessage {
	tenant := map[string]any{"status": "active"}

	for k := range 40 {
		tenant[fmt.Sprintf("key_%02d", k)] = "value"
	}

	var menus []any

	for n := range 500 {
		menus = append(menus, map[string]any{"app_id": n, "name": strings.Repeat("x", 300), "agents": []any{map[string]any{"agent_id": n}}})
	}

	tenant["menus"] = menus
	doc, _ := json.Marshal(map[string]any{"_id": "t1", "version": "v", "deleted": false, "tenant": tenant})

	return doc
}

func BenchmarkProjector(b *testing.B) {
	doc := benchDoc()

	for _, tc := range []struct {
		name   string
		fields []string
	}{
		{"two", []string{"version", "deleted"}},
		{"nested", []string{"tenant.status"}},
		{"exclude", []string{"-tenant.menus"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			p := newProjector(tc.fields)

			b.SetBytes(int64(len(doc)))
			b.ReportAllocs()

			for range b.N {
				p.apply(doc)
			}
		})

		b.Run(tc.name+"-old", func(b *testing.B) {
			for range b.N {
				oldProject(tc.fields, doc)
			}
		})
	}
}
