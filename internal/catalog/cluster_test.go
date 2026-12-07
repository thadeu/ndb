package catalog_test

import (
	"errors"
	"testing"

	"github.com/thadeu/ndb/internal/catalog"
)

func TestClusterByIsCheckedAndCanChange(t *testing.T) {
	c, _ := open(t, catalog.Options{})

	for _, bad := range []string{"a,,b", "a,a", "_raw", "$x", "a,b,c,d,e"} {
		if _, err := c.Ensure(catalog.Def{Name: "bad", ClusterBy: bad}, catalog.FromCode); !errors.Is(err, catalog.ErrInvalid) {
			t.Fatalf("cluster_by %q: err %v, want invalid", bad, err)
		}
	}

	def, err := c.Ensure(catalog.Def{Name: "notes", ClusterBy: " tenant , at "}, catalog.FromCode)
	if err != nil {
		t.Fatal(err)
	}

	if def.ClusterBy != "tenant,at" || len(def.ClusterFields()) != 2 {
		t.Fatalf("cluster_by %q", def.ClusterBy)
	}

	if def, err = c.Ensure(catalog.Def{Name: "notes", ClusterBy: "tenant"}, catalog.FromCode); err != nil || def.ClusterBy != "tenant" {
		t.Fatalf("change: %q %v", def.ClusterBy, err)
	}

	if def, err = c.Ensure(catalog.Def{Name: "notes", Indexes: []string{"at"}}, catalog.FromCode); err != nil || def.ClusterBy != "tenant" {
		t.Fatalf("a declaration without cluster_by kept %q %v", def.ClusterBy, err)
	}

	if part := catalog.PartitionDef(catalog.Def{Name: "logs", PartitionBy: "month", ClusterBy: "tenant"}, "logs-2026-01"); part.ClusterBy != "tenant" {
		t.Fatalf("partition cluster_by %q", part.ClusterBy)
	}

	if _, err := c.Ensure(catalog.Def{Name: "direct", Write: catalog.Direct, Path: "x/*.ndjson", ClusterBy: "a"}, catalog.FromCode); !errors.Is(err, catalog.ErrInvalid) {
		t.Fatalf("direct with cluster_by: %v", err)
	}
}
