package catalog_test

import (
	"bytes"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/up1x/up1x/kernel/jcs"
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
	doc, err := r.cat.FilesSchema()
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
