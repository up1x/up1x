package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/spec"
)

func TestTheColumnsOfTheKernelKindsAreFieldsOfTheirSchemas(t *testing.T) {
	t.Parallel()
	names := kinds.KernelNames()
	for _, n := range names {
		k := &catalog.Kind{Group: kinds.Group, Version: kinds.KernelVersion, Names: n, Origin: kinds.OriginKernel}
		info := kindInfo(k)
		if len(info.Columns) == 0 {
			t.Errorf("%s has no columns", k.Names.Kind)
		}
		b, err := spec.KindSchema(k.Names.Kind)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatal(err)
		}
		compiled, err := schema.Compile(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, col := range info.Columns {
			// The schema of a kind that files declare is that of its spec, so
			// it does not have what the kernel writes in the status.
			if k.Names.Kind == kinds.Package && col.Path == ".status.source" {
				continue
			}
			nodes, path := []schema.Node{compiled.Root()}, col.Path
			if _, whole := doc["properties"].(map[string]any)["spec"]; !whole {
				path = strings.TrimPrefix(path, ".spec")
			}
			for name := range strings.SplitSeq(strings.TrimPrefix(path, "."), ".") {
				nodes = schema.Members(nodes, name)
			}
			if len(nodes) == 0 {
				t.Errorf("the column %s of %s shows %s, which its schema does not have", col.Name, k.Names.Kind, col.Path)
			}
		}
	}
	if len(names) != len(kernelColumns) {
		t.Errorf("%d kernel kinds and columns for %d", len(names), len(kernelColumns))
	}
}
