package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/yamlval"
)

func TestTheColumnsOfTheOfficialPackagesAreFieldsOfTheirSchemas(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "..", "plugins", "*", "defs", "*.yaml"))
	if err != nil || len(files) < 9 {
		t.Fatalf("found the Definitions %v, %v; want those of every Package", files, err)
	}
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		docs, err := yamlval.Parse(name, data)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range docs {
			var def kinds.DefinitionSpec
			if err := value.UnmarshalValue(d.Value["spec"], &def); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			for _, v := range def.Versions {
				if len(v.Columns) == 0 {
					t.Errorf("%s: %s has no columns", name, def.Names.Kind)
				}
				for _, c := range v.Columns {
					part, path, _ := strings.Cut(strings.TrimPrefix(c.Path, "."), ".")
					if part == "status" {
						// The schema of the status is that of its outputs.
						path = strings.TrimPrefix(path, "outputs.")
					}
					doc := map[string]map[string]any{"spec": v.Schema.Spec, "status": v.Schema.Status}[part]
					if doc == nil {
						t.Errorf("%s: the column %s shows %s, which is neither in the spec nor in the status", name, c.Name, c.Path)
						continue
					}
					compiled, err := schema.Compile(doc)
					if err != nil {
						t.Fatal(err)
					}
					nodes := []schema.Node{compiled.Root()}
					for field := range strings.SplitSeq(path, ".") {
						nodes = schema.Members(nodes, field)
					}
					if len(nodes) == 0 {
						t.Errorf("%s: the column %s shows %s, which its schema does not have", name, c.Name, c.Path)
					}
				}
			}
		}
	}
}
