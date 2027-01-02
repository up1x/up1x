package catalog_test

import (
	"bytes"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/up1x/up1x/kernel/jcs"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/yamlval"
)

// general returns a general validator of the schema doc.
func general(t *testing.T, doc map[string]any) *jsonschema.Schema {
	t.Helper()
	b, err := jcs.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	in, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("file:///schema.json", in); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("file:///schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestTheFilesSchemaDescribesEveryDocumentOfAWorkspace(t *testing.T) {
	r := mustInstall(t, with(webPackage(), map[string]string{"up1x.yaml": workspaceFile("", "web")}))
	doc, err := r.cat.FilesSchema(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := general(t, doc)
	const web, kernel = "apiVersion: web.example.com/v1\nkind: WebApp\n", "apiVersion: up1x.dev/v1alpha1\n"
	want := map[string]bool{
		"up1x: 1\nproject: { name: shop, description: d, profile: local }\npackages: [./x]\ninclude: [a/*.yaml]\n":            true,
		"up1x: 1\nproject: { name: shop }\nwebapps: { a: { image: x, metadata: { labels: { env: prod } } } }\n":               true,
		"up1x: 1\nproject: { name: shop }\nwebapps: { a: { image: 1 } }\n":                                                    false,
		"up1x: 1\nproject: { name: shop }\nwebapps: { a: { imge: x } }\n":                                                     false,
		"up1x: 1\nproject: { name: shop }\nwebapps: { a: { metadata: { name: x } } }\n":                                       false,
		"up1x: 1\nproject: { name: shop }\nothers: { a: {} }\n":                                                               false,
		"up1x: 1\nproject: { name: shop, nope: x }\n":                                                                         false,
		"up1x: 1\nproject: { name: shop }\ndescription: d\n":                                                                  false,
		"up1x: 2\nproject: { name: shop }\n":                                                                                  false,
		web + "metadata: { name: a }\nspec: { image: x }\n":                                                                   true,
		web + "metadata: { name: a, namespace: default, annotations: { up1x.dev/ownership: observed } }\n":                    true,
		web + "metadata: { name: a, annotations: { up1x.dev/ownership: adopted } }\n":                                         false,
		web + "metadata: { name: a, ownership: observed }\n":                                                                  false,
		"up1x: 1\nproject: { name: shop }\nwebapps: { a: { metadata: { annotations: { up1x.dev/ownership: observed } } } }\n": true,
		"up1x: 1\nproject: { name: shop }\nwebapps: { a: { metadata: { ownership: observed } } }\n":                           false,
		web + "metadata: { name: a }\nspec: { imge: x }\n":                                                                    false,
		web + "metadata: { name: a, uid: x }\n":                                                                               false,
		web + "metadata: { name: a }\nstatus: {}\n":                                                                           false,
		web + "metadata: { name: A }\n":                                                                                       false,
		kernel + "kind: Project\nmetadata: { name: shop }\nspec: { description: d, webapps: { a: { image: x } } }\n":          true,
		kernel + "kind: Secret\nmetadata: { name: s }\nspec: { source: store, keys: [token] }\n":                              true,
		kernel + "kind: Secret\nmetadata: { name: s }\nspec: { value: x }\n":                                                  false,
		kernel + "kind: Policy\nmetadata: { name: p }\nspec: { decision: deny }\n":                                            true,
		kernel + "kind: Definition\nmetadata: { name: p }\nspec: {}\n":                                                        false,
		kernel + "kind: Run\nmetadata: { name: p }\nspec: {}\n":                                                               false,
	}
	got := map[string]bool{}
	for text := range want {
		docs, err := yamlval.Parse("up1x.yaml", []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		got[text] = s.Validate(docs[0].Value) == nil
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("valid (-want +got):\n%s", diff)
	}
}

func TestTheFilesSchemaComparesEachStepThatAnObjectHoldsWithItsTarget(t *testing.T) {
	t.Parallel()
	official := officialPackages(t)
	var builtIn []manifest.Manifest
	for _, p := range official {
		builtIn = append(builtIn, p.Objects(kinds.ProfileLocal)...)
	}
	cat := installOfficial(t).cat
	doc, err := cat.FilesSchema(builtIn)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := cat.FilesSchema(builtIn); err != nil || !cmp.Equal(doc, again) {
		t.Errorf("the schema is another one the second time: %v", err)
	}
	s := general(t, doc)
	const exec = "target: host/local, action: exec, with: "
	for step, want := range map[string]bool{
		"{ name: a, " + exec + "{ argv: [ls] } }": true,
		"{ " + exec + "{ argv: [\"${inputs.a}\"], output: integer }, when: \"steps.a.phase == 'Failed'\", timeout: 5m }": true,
		"{ " + exec + "{ arg: [ls] } }":                                                             false,
		"{ " + exec + "{ argv: ls } }":                                                              false,
		"{ target: host/local, action: exek }":                                                      false,
		"{ target: host/local }":                                                                    false,
		"{ action: exec }":                                                                          false,
		"{ target: command/build, action: run, with: { anything: 1 } }":                             true,
		"{ target: workflow/other, action: run }":                                                   true,
		"{ target: later/a, action: anything }":                                                     true,
		"{ name: q, ask: { type: choice, prompt: Where, options: [a] } }":                           true,
		"{ name: q, ask: { prompt: Where } }":                                                       false,
		"{ name: q, asks: { type: text, prompt: Where } }":                                          false,
		"{ parallel: [{ target: host/local, action: probe }, { target: command/a, action: run }] }": true,
		"{ parallel: [{ target: host/local, action: exek }] }":                                      false,
		"{ parallel: [{ target: host/local, action: probe }], when: true }":                         false,
		"{ target: command/a, action: run, forEach: [1] }":                                          false,
	} {
		for _, list := range []string{"steps: [" + step + "]", "steps: [{ target: command/a, action: run }], finally: [" + step + "]"} {
			docs, err := yamlval.Parse("up1x.yaml", []byte("up1x: 1\nproject: { name: shop }\nworkflows: { w: { "+list+" } }\n"))
			if err != nil {
				t.Fatal(err)
			}
			if got := s.Validate(docs[0].Value) == nil; got != want {
				t.Errorf("valid(%s) = %t, want %t", list, got, want)
			}
		}
	}
	step := doc["$defs"].(map[string]any)["flow.up1x.dev.Workflow"].(map[string]any)["$defs"].(map[string]any)["up1x.step"].(map[string]any)
	targets := step["properties"].(map[string]any)["target"].(map[string]any)["examples"].([]any)
	if !slices.Contains(targets, any("host/local")) || !slices.Contains(targets, any("workflow/")) || slices.Contains(targets, any("compose/")) {
		t.Errorf("targets = %v, want those of every kind, and none of a child", targets)
	}
}
