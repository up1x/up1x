package catalog_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/expr"
)

// stackFiles are a workspace with the Package web, whose plugin owns
// Service and Database, the Package notify, which brings the Interface
// Notifier, and the Package stack, which brings the Composition Site whose
// body is site.
func stackFiles(site string) map[string]string {
	return map[string]string{
		"up1x.yaml":                  workspaceFile("", "web", "notify", "stack"),
		"pkgs/web/up1x-package.yaml": pluginPackage("web", "1.0.0", "{ kinds: [Service, Database], actions: true }", ""),
		"pkgs/web/bin/plugin":        "#!/bin/sh\n",
		"pkgs/web/defs/service.yaml": definition("web.example.com", "Service", "services",
			"  names: { kind: Service, plural: services, singular: service }\n  owner: { plugin: web }\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { image: { type: string }, host: { type: string }, later: { type: object, x-up1x-template: false } } }, status: { type: object, properties: { url: { type: string } } } } }]\n"+
				"  actions: [{ name: deploy, traits: "+userTraits+" }]\n"),
		"pkgs/web/defs/database.yaml": definition("web.example.com", "Database", "databases",
			"  names: { kind: Database, plural: databases, singular: database }\n  owner: { plugin: web }\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { size: { type: string } } }, status: { type: object, properties: { host: { type: string } } } } }]\n"+
				"  actions: [{ name: create, traits: "+userTraits+" }]\n"),
		"pkgs/notify/up1x-package.yaml": "package: { name: notify, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/notify/defs/notifier.yaml": definition("notify.example.com", "Notifier", "notifiers",
			"  abstract: true\n  versions: [{ name: v1, served: true, storage: true }]\n"+
				"  actions: [{ name: send, inputs: { properties: { text: { type: string } } }, traits: "+userTraits+" }]\n"),
		"pkgs/stack/up1x-package.yaml": "package: { name: stack, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/stack/defs/site.yaml": definition("stack.example.com", "Site", "sites",
			"  names: { kind: Site, plural: sites, singular: site }\n  owner: { compose: true }\n"+
				"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { image: { type: string }, notifier: { type: string, x-up1x-ref: { interface: notify.example.com/v1 } }, notifiers: { type: array, x-up1x-ref: { interface: notify.example.com/v1, many: true } } } }, status: { type: object, properties: { url: { type: string } } } } }]\n"+
				site),
	}
}

const siteFile = "pkgs/stack/defs/site.yaml"

// siteChildren are the children db and web of a Site, web reading the host
// that db gives.
const siteChildren = "  compose:\n" +
	"    - { id: db, template: { apiVersion: web.example.com/v1, kind: Database, spec: { size: small } } }\n" +
	"    - { id: web, template: { apiVersion: web.example.com/v1, kind: Service, spec: { image: \"${self.spec.image}\", host: \"${db.status.outputs.host}\" } } }\n"

func TestCompositionIsCompiledAtInstall(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, stackFiles(siteChildren+
		"  composeStatus:\n    ready: \"web.status.conditions.exists(c, c.type == 'Ready' && c.status == 'True')\"\n    outputs: { url: \"${web.status.outputs.url}\" }\n"+
		"  actions:\n    - name: deploy\n      calls:\n        - { id: up, child: web, action: deploy }\n        - { id: tell, slot: notifier, action: send, with: { text: \"up at ${calls.up.outputs.url}\" } }\n"))
	k, err := r.cat.Kind("Site")
	if err != nil {
		t.Fatal(err)
	}
	c := k.Composition()
	if c == nil {
		t.Fatal("Site has no Composition")
	}
	var ids []string
	for _, i := range c.Order {
		ids = append(ids, c.Children[i].ID)
	}
	if diff := cmp.Diff([]string{"db", "web"}, ids); diff != "" {
		t.Errorf("order (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{"db"}, c.Children[1].After); diff != "" {
		t.Errorf("web comes after (-want +got):\n%s", diff)
	}
	if c.Ready == nil || c.Outputs == nil {
		t.Error("composeStatus is not compiled")
	}
	deploy := c.Actions["deploy"]
	if deploy == nil || len(deploy.Calls) != 2 || deploy.Calls[1].Interface == nil || deploy.Calls[1].With == nil {
		t.Fatalf("calls of deploy: %+v", deploy)
	}
}

func TestAChildKeepsTheTextOfAFieldMarkedNotATemplate(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, stackFiles("  compose:\n"+
		"    - { id: web, template: { apiVersion: web.example.com/v1, kind: Service, spec: { image: \"${self.spec.image}\", later: { text: \"${event.data.x}\" } } } }\n"))
	k, err := r.cat.Kind("Site")
	if err != nil {
		t.Fatal(err)
	}
	spec := k.Composition().Children[0].Spec
	if !spec.Template("/image") || spec.Template("/later/text") {
		t.Errorf("templates = %v, want /image only", spec.Templates())
	}
}

func TestCompositionRules(t *testing.T) {
	t.Parallel()
	child := func(id, kind, spec string) string {
		return "    - { id: " + id + ", template: { apiVersion: web.example.com/v1, kind: " + kind + ", spec: " + spec + " } }\n"
	}
	tests := []struct {
		name, site, msg string
	}{
		{"kind from a template", "  compose:\n    - { id: db, template: { apiVersion: web.example.com/v1, kind: \"${self.spec.k}\" } }\n", "the kind of a template is written literally"},
		{"apiVersion from a template", "  compose:\n    - { id: db, template: { apiVersion: \"web.example.com/${self.spec.v}\", kind: Database } }\n", "the apiVersion of a template is written literally"},
		{"unknown kind", "  compose:\n" + child("db", "Cache", "{}"), `web.example.com/Cache`},
		{"kernel kind", "  compose:\n    - { id: s, template: { apiVersion: up1x.dev/v1alpha1, kind: Secret } }\n", "a Composition renders objects of kinds from Packages"},
		{"child reads the conditions of another", "  compose:\n" + child("db", "Database", "{}") + child("web", "Service", `{ host: "${db.status.conditions[0].type}" }`), "undefined field 'conditions'"},
		{"children read each other", "  compose:\n" + child("db", "Database", `{ size: "${web.status.outputs.url}" }`) + child("web", "Service", `{ host: "${db.status.outputs.host}" }`), "children read each other's outputs in a cycle: db reads web reads db"},
		{"child reads refs", "  compose:\n" + child("db", "Database", `{ size: "${refs['database/x'].status.outputs.host}" }`), "undeclared reference to 'refs'"},
		{"child id twice", "  compose:\n" + child("db", "Database", "{}") + child("db", "Database", "{}"), "child db is declared twice"},
		{"same name twice", "  compose:\n    - { id: a, template: { apiVersion: web.example.com/v1, kind: Database, metadata: { name: main } } }\n    - { id: b, template: { apiVersion: web.example.com/v1, kind: Database, metadata: { name: main } } }\n", "children a and b are both"},
		{"kernel label", "  compose:\n    - { id: db, template: { apiVersion: web.example.com/v1, kind: Database, metadata: { labels: { up1x.dev/parent: x } } } }\n", "which the kernel keeps for its own labels"},
		{"slot with many objects", siteChildren + "  actions: [{ name: tell, calls: [{ id: a, slot: notifiers, action: send }] }]\n", "slot notifiers holds many objects"},
		{"call names no child", siteChildren + "  actions: [{ name: deploy, calls: [{ id: a, child: cache, action: deploy }] }]\n", `child names no child of the Composition: "cache"`},
		{"call of an action the child lacks", siteChildren + "  actions: [{ name: deploy, calls: [{ id: a, child: db, action: deploy }] }]\n", `has no action "deploy"`},
		{"call names child and slot", siteChildren + "  actions: [{ name: deploy, calls: [{ id: a, child: web, slot: notifier, action: deploy }] }]\n", "exactly one of child and slot"},
		{"call of a field that is no slot", siteChildren + "  actions: [{ name: deploy, calls: [{ id: a, slot: image, action: send }] }]\n", "field image is not a slot"},
		{"call id twice", siteChildren + "  actions: [{ name: deploy, calls: [{ id: a, child: web, action: deploy }, { id: a, child: db, action: create }] }]\n", "call a is declared twice"},
		{"with reads a later call", siteChildren + "  actions: [{ name: deploy, calls: [{ id: a, child: web, action: deploy, with: { x: \"${calls.b.outputs.url}\" } }, { id: b, child: web, action: deploy }] }]\n", "undefined field 'b'"},
		{"ready is not a bool", siteChildren + "  composeStatus: { ready: \"'yes'\" }\n", "composeStatus.ready gives string"},
		{"output the schema lacks", siteChildren + "  composeStatus: { outputs: { port: \"${web.status.outputs.url}\" } }\n", "port is not an output that the schema allows"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := install(t, stackFiles(tt.site), nil)
			wantProblem(t, r.err, siteFile, tt.msg)
		})
	}
}

func TestComposeStatusReadsTheConditionsOfChildren(t *testing.T) {
	t.Parallel()
	mustInstall(t, stackFiles(siteChildren+"  composeStatus:\n    ready: \"web.status.conditions.exists(c, c.type == 'Ready' && c.status == 'True')\"\n"))
}

func TestCallsOnlyBelongToCompositions(t *testing.T) {
	t.Parallel()
	files := stackFiles(siteChildren)
	files["pkgs/web/defs/database.yaml"] = strings.Replace(files["pkgs/web/defs/database.yaml"],
		"actions: [{ name: create, traits: "+userTraits+" }]", "actions: [{ name: create, calls: [{ id: a, child: x }], traits: "+userTraits+" }]", 1)
	r := install(t, files, nil)
	wantProblem(t, r.err, "pkgs/web/defs/database.yaml", "which only an action of a Composition has")
}

func TestCompositionsDoNotContainEachOther(t *testing.T) {
	t.Parallel()
	files := stackFiles("  compose: [{ id: inner, template: { apiVersion: stack.example.com/v1, kind: Shop } }]\n")
	files["pkgs/stack/defs/shop.yaml"] = definition("stack.example.com", "Shop", "shops",
		"  owner: { compose: true }\n  compose: [{ id: outer, template: { apiVersion: stack.example.com/v1, kind: Site } }]\n")
	r := install(t, files, nil)
	wantProblem(t, r.err, siteFile, "Compositions contain each other in a cycle")
}

func TestCompositionsNestAtMostTenDeep(t *testing.T) {
	t.Parallel()
	files := stackFiles("  compose: [{ id: c, template: { apiVersion: stack.example.com/v1, kind: Level1 } }]\n")
	for i := 1; i <= 10; i++ {
		body := "  owner: { compose: true }\n"
		if i < 10 {
			body += "  compose: [{ id: c, template: { apiVersion: stack.example.com/v1, kind: Level" + strconv.Itoa(i+1) + " } }]\n"
		}
		files["pkgs/stack/defs/level"+strconv.Itoa(i)+".yaml"] = definition("stack.example.com", "Level"+strconv.Itoa(i), "levels"+strconv.Itoa(i), body)
	}
	// Site holds Level1, which holds Level2 and so on to Level10: eleven
	// levels.
	r := install(t, files, nil)
	wantProblem(t, r.err, siteFile, "Compositions nest more than 10 deep")
	// Level1 to Level10 alone are ten levels.
	delete(files, siteFile)
	files["up1x.yaml"] = workspaceFile("", "web", "notify", "stack")
	if r := install(t, files, nil); r.err != nil {
		t.Errorf("ten nested Compositions: %v", r.err)
	}
}

func TestCallInputsAreNotKnownUntilEarlierCallsGiveThem(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, stackFiles(siteChildren+
		"  actions:\n    - name: deploy\n      inputs: { properties: { note: { type: string } } }\n      calls:\n"+
		"        - { id: up, child: web, action: deploy }\n"+
		"        - { id: tell, slot: notifier, action: send, with: { text: \"${inputs.note} at ${calls.up.outputs.url}\" } }\n"+
		"      outputs: { url: \"${calls.up.outputs.url}\" }\n"))
	k, err := r.cat.Kind("Site")
	if err != nil {
		t.Fatal(err)
	}
	deploy := k.Composition().Actions["deploy"]
	vars := map[string]any{"inputs": map[string]any{"note": "shop"}}
	with, err := deploy.Calls[1].With.Eval(nil, vars, expr.Attribute{"calls", "up", "outputs"})
	if err != nil {
		t.Fatal(err)
	}
	attrs, unknown := expr.Unknown(with.(map[string]any)["text"])
	if !unknown || !cmp.Equal(attrs, []string{"calls.up.outputs"}) {
		t.Errorf("text = %v, want a value not known yet that depends on calls.up.outputs", with)
	}
	vars["calls"] = map[string]any{"up": map[string]any{"outputs": map[string]any{"url": "http://shop"}}}
	with, err = deploy.Calls[1].With.Eval(nil, vars)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]any{"text": "shop at http://shop"}, with); diff != "" {
		t.Errorf("with once up has run (-want +got):\n%s", diff)
	}
	out, err := deploy.Outputs.Eval(nil, vars)
	if err != nil || out.(map[string]any)["url"] != "http://shop" {
		t.Errorf("outputs = %v, %v", out, err)
	}
}

func TestCompositionImplementsAnInterfaceWithTheTraitsOfItsCalls(t *testing.T) {
	t.Parallel()
	site := func(traits string) map[string]string {
		files := stackFiles(siteChildren + "  implements: [{ interface: notify.example.com/v1 }]\n" +
			"  actions:\n    - { name: send, inputs: { properties: { text: { type: string } } }, calls: [{ id: up, child: web, action: deploy }]" + traits + " }\n")
		files["pkgs/notify/defs/notifier.yaml"] = strings.Replace(files["pkgs/notify/defs/notifier.yaml"], "reversibility: reversible", "reversibility: irreversible", 1)
		return files
	}
	// send calls deploy of web, which is reversible, and the Interface
	// says irreversible at least.
	r := install(t, site(""), nil)
	wantProblem(t, r.err, siteFile, "has a lighter reversibility than the Interface")
	if r := install(t, site(", traits: { reversibility: irreversible }"), nil); r.err != nil {
		t.Errorf("Install with traits that make send irreversible: %v", r.err)
	}
}

func TestWideCompositionsInstallQuickly(t *testing.T) {
	t.Parallel()
	files := stackFiles("  compose:\n    - { id: top, template: { apiVersion: stack.example.com/v1, kind: Level1 } }\n")
	// Level1 to Level9 each hold four of the next, and Level10 holds web: a
	// tree of 4^9 objects whose depth install checks without walking it.
	for i := 1; i <= 10; i++ {
		var compose string
		if i < 10 {
			for j := range 4 {
				compose += "    - { id: c" + strconv.Itoa(j) + ", template: { apiVersion: stack.example.com/v1, kind: Level" + strconv.Itoa(i+1) + " } }\n"
			}
		} else {
			compose = "    - { id: web, template: { apiVersion: web.example.com/v1, kind: Service } }\n"
		}
		name := "Level" + strconv.Itoa(i)
		files["pkgs/stack/defs/level"+strconv.Itoa(i)+".yaml"] = definition("stack.example.com", name, "level"+strconv.Itoa(i)+"s",
			"  owner: { compose: true }\n  compose:\n"+compose)
	}
	r := install(t, files, nil)
	// Site holds Level1, so it nests eleven deep.
	wantProblem(t, r.err, siteFile, "Compositions nest more than 10 deep")
	// Level1 nests ten deep, but renders about 4^9 objects.
	wantProblem(t, r.err, "pkgs/stack/defs/level1.yaml", "renders more than 1000 objects with its children")
	if has(asErrors(t, r.err), "pkgs/stack/defs/level6.yaml", "renders more than") {
		t.Error("Level6, which renders 597 objects, is rejected")
	}
}

func TestCompositionsRenderAtMostAThousandObjects(t *testing.T) {
	t.Parallel()
	level := func(kind, child string, n int) string {
		compose := ""
		for j := range n {
			compose += "    - { id: c" + strconv.Itoa(j) + ", template: { apiVersion: " + child + " } }\n"
		}
		return definition("stack.example.com", kind, strings.ToLower(kind)+"s", "  owner: { compose: true }\n  compose:\n"+compose)
	}
	files := stackFiles("  compose:\n    - { id: top, template: { apiVersion: stack.example.com/v1, kind: Outer } }\n")
	// Outer holds ten Inner, each of which holds ten Service: 1+10+100 = 111
	// objects, and Site holds Outer: 112.
	files["pkgs/stack/defs/outer.yaml"] = level("Outer", "stack.example.com/v1, kind: Inner", 10)
	files["pkgs/stack/defs/inner.yaml"] = level("Inner", "web.example.com/v1, kind: Service", 10)
	if r := install(t, files, nil); r.err != nil {
		t.Fatalf("Install: %v", r.err)
	}
	// With a hundred Service each, Outer renders 1+10+1000 objects.
	files["pkgs/stack/defs/inner.yaml"] = level("Inner", "web.example.com/v1, kind: Service", 100)
	r := install(t, files, nil)
	wantProblem(t, r.err, "pkgs/stack/defs/outer.yaml", "renders more than 1000 objects")
	if has(asErrors(t, r.err), "pkgs/stack/defs/inner.yaml", "renders more than") {
		t.Error("Inner, which renders 101 objects, is rejected")
	}
}

func TestTheHeaviestTraitsOfACompositionAreThoseOfWhatItCalls(t *testing.T) {
	t.Parallel()
	files := stackFiles(siteChildren + "  actions:\n" +
		"    - { name: up, calls: [{ id: a, child: web, action: deploy }] }\n" +
		"    - { name: written, traits: { privilege: root }, calls: [{ id: a, child: web, action: deploy }] }\n" +
		"    - { name: tell, calls: [{ id: a, child: web, action: deploy }, { id: b, slot: notifier, action: send }] }\n" +
		"    - { name: none, calls: [] }\n")
	// What a condition may add counts, and so does what the root files do.
	files["pkgs/web/defs/service.yaml"] = strings.Replace(files["pkgs/web/defs/service.yaml"], "traits: "+userTraits+" }",
		"traits: "+userTraits+", traitsWhen: [{ when: \"has(self.spec.host)\", set: { runsPrograms: true } }] }", 1)
	files["pkgs/stack/defs/block.yaml"] = definition("stack.example.com", "Block", "blocks", "  owner: { compose: true }\n"+
		"  compose: [{ id: site, template: { apiVersion: stack.example.com/v1, kind: Site } }]\n"+
		"  actions: [{ name: up, calls: [{ id: a, child: site, action: up }, { id: b, child: site, action: up }] }]\n")
	files["up1x.yaml"] += "traits: [{ kind: Site, action: up, set: { reversibility: irreversible } }]\n"
	r := mustInstall(t, files)
	for name, want := range map[string]string{
		"Site up": "write irreversible user true", "Site written": "write reversible root true", "Site tell": "write irreversible root true",
		"Site none": "write irreversible root true", "Block up": "write irreversible user true", "Service deploy": "write reversible user true",
	} {
		kind, action, _ := strings.Cut(name, " ")
		k, err := r.cat.Kind(kind)
		if err != nil {
			t.Fatal(err)
		}
		tr := k.HeaviestTraits(action)
		if got := fmt.Sprint(tr.Effect, " ", tr.Reversibility, " ", tr.Privilege, " ", *tr.RunsPrograms); got != want {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
}

// apiFiles are a workspace with the Package api, whose plugin owns Api, with an if like
// that of a real one, and the Package stack, whose Composition Site has body as its
// compose and actions.
func apiFiles(body string) map[string]string {
	return map[string]string{
		"up1x.yaml":                  workspaceFile("", "api", "stack"),
		"pkgs/api/up1x-package.yaml": pluginPackage("api", "1.0.0", "{ kinds: [Api], actions: true }", ""),
		"pkgs/api/bin/plugin":        "#!/bin/sh\n",
		"pkgs/api/defs/api.yaml": definition("api.example.com", "Api", "apis", `  owner: { plugin: api }
  versions:
    - name: v1
      schema:
        spec:
          type: object
          required: [baseURL]
          properties:
            baseURL: { type: string }
            retries: { type: integer }
            labels: { type: object, additionalProperties: { type: string } }
            token: { type: string, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }
            auth:
              type: object
              required: [type]
              properties: { type: { enum: [bearer, header] }, name: { type: string } }
              if: { properties: { type: { const: header } } }
              then: { required: [name] }
              else: { not: { required: [name] } }
            check:
              oneOf:
                - { type: object, required: [port], properties: { kind: { const: tcp }, port: { type: integer } } }
                - { type: object, required: [path], properties: { kind: { const: http }, path: { type: string } } }
            inputs: { type: object }
            next: { $ref: "#/$defs/next" }
          $defs: { next: { type: object, properties: { next: { $ref: "#/$defs/next", default: {} } } } }
  actions:
    - { name: get, traits: `+userTraits+`, inputs: { type: object, required: [path], properties: { path: { type: string }, limit: { type: integer }, key: { type: string, x-up1x-sensitive: true } } } }
    - { name: ping, traits: `+userTraits+` }
    - { name: call, traits: `+userTraits+`, inputsFrom: { path: spec.inputs } }
`),
		"pkgs/stack/up1x-package.yaml": "package: { name: stack, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/stack/defs/site.yaml": definition("stack.example.com", "Site", "sites", `  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { url: { type: string }, port: { type: integer }, size: { type: number }, auth: { enum: [bearer, header] }, any: {} } } } }]
`+body),
	}
}

// siteOf is the compose of a Site whose child api has the spec, each on a line of its own.
func siteOf(spec string) string {
	return "  compose:\n    - id: api\n      template:\n        apiVersion: api.example.com/v1\n        kind: Api\n        spec: " + spec + "\n"
}

func TestAChildIsCheckedAgainstTheSchemaOfItsKind(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ spec, msg string }{
		"a field that is not there":           {`{ baseURL: x, baseUrl: y }`, `child api of kind api.example.com/Api: unknown field "baseUrl"; did you mean "baseURL"?`},
		"one that an expression gives":        {`{ baseURL: x, baseUrl: "${self.spec.url}" }`, `unknown field "baseUrl"; did you mean "baseURL"?`},
		"a value of another type":             {`{ baseURL: 5 }`, `child api of kind api.example.com/Api: got number, want string`},
		"a required field left out":           {`{}`, `missing required field "baseURL"`},
		"a number for text":                   {`{ baseURL: "${self.spec.size}" }`, `child api of kind api.example.com/Api: the expression gives number, want string; write string(...) around it`},
		"a whole number mixed with text":      {`{ baseURL: x, retries: "0${self.spec.port}" }`, `the expression gives string, want integer`},
		"a list for text":                     {`{ baseURL: "${[self.spec.port]}" }`, `the expression gives array, want string`},
		"text for an integer":                 {`{ baseURL: x, retries: "${self.spec.port}0" }`, `the expression gives string, want integer`},
		"an expression that reads nothing":    {`{ baseURL: "${1.5}" }`, `the expression gives the number 1.5, and only a whole number becomes text by itself; write string(...) around it`},
		"a type beside an unknown value":      {`{ baseURL: "${self.spec.url}", retries: many }`, `got string, want integer`},
		"a value that a branch rejects":       {`{ baseURL: "${self.spec.url}", auth: { type: header } }`, `missing required field "name"`},
		"a value that no branch takes":        {`{ baseURL: "${self.spec.url}", check: { kind: tcp } }`, `missing required field "port"`},
		"a field of an object with an if":     {`{ baseURL: x, auth: { type: "${self.spec.auth}", nam: y } }`, `unknown field "nam"; did you mean "name"?`},
		"a free field of another type":        {`{ baseURL: x, labels: { a: "${self.spec.size}" } }`, `the expression gives number, want string`},
		"an expression that always fails":     {`{ baseURL: "${string(1 / 0)}", retries: "${[1][5]}" }`, `division by zero`},
		"a member that the expression misses": {`{ baseURL: x, auth: { name: "${self.spec.url}" } }`, `missing required field "type"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := install(t, apiFiles(siteOf(tc.spec)), nil)
			wantProblem(t, r.err, siteFile, tc.msg)
			for _, e := range asErrors(t, r.err) {
				if e.Pos.Line != 14 {
					t.Errorf("problem %v, want all on line 14, that of the spec", e)
				}
			}
		})
	}
	for name, spec := range map[string]string{
		"if with an unknown value":            `{ baseURL: x, auth: { type: "${self.spec.auth}" } }`,
		"else with an unknown value":          `{ baseURL: x, auth: { type: "${self.spec.auth}", name: y } }`,
		"oneOf with an unknown value":         `{ baseURL: x, check: { kind: http, path: "${self.spec.url}" } }`,
		"oneOf that an unknown value chooses": `{ baseURL: x, check: { kind: "${self.spec.url}", path: y } }`,
		"free fields":                         `{ baseURL: x, labels: { a: b, c: "${self.spec.url}" } }`,
		"an expression that may fail":         `{ baseURL: "${has(self.spec.url) ? self.spec.url : string(1 / 0)}", retries: "${self.spec.port > 1 || 1 / 0 > 1 ? 1 : 2}" }`,
		"a whole number for text":             `{ baseURL: "${self.spec.port}", labels: { a: "${self.spec.port}", b: "${1 + 1}" } }`,
		"a bool for text":                     `{ baseURL: "${self.spec.port > 1}" }`,
		"defaults that hold themselves":       `{ baseURL: x, next: {} }`,
		"an expression of any type":           `{ baseURL: "${self.spec.any}", labels: "${self.spec.any}" }`,
		"a number for an integer":             `{ baseURL: x, retries: "${self.spec.size}" }`,
		"a Secret for a sensitive value":      `{ baseURL: x, token: { secret: api, key: "${self.spec.url}" } }`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mustInstall(t, apiFiles(siteOf(spec)))
		})
	}
}

func TestTheInputsOfACallAreCheckedAgainstItsAction(t *testing.T) {
	t.Parallel()
	site := func(inputs, call string) map[string]string {
		return apiFiles(siteOf("{ baseURL: x }") + "  actions:\n    - name: show\n      inputs: " + inputs + "\n      calls:\n        - " + call + "\n")
	}
	for name, tc := range map[string]struct{ inputs, call, msg string }{
		"an input that is not there":             {"{}", `{ id: a, child: api, action: get, with: { path: /, limt: 5 } }`, `action get of kind api.example.com/Api: unknown field "limt"; did you mean "limit"?`},
		"a value of another type":                {"{}", `{ id: a, child: api, action: get, with: { path: 5 } }`, `action get of kind api.example.com/Api: got number, want string`},
		"an expression of another type":          {"{ properties: { num: { type: number } } }", `{ id: a, child: api, action: get, with: { path: "${inputs.num}" } }`, `the expression gives number, want string`},
		"a required input left out":              {"{ properties: { num: { type: integer } } }", `{ id: a, child: api, action: get }`, `missing required field "path"`},
		"an input that the parent does not take": {"{ type: object, additionalProperties: false }", `{ id: a, child: api, action: get }`, `missing required field "path"`},
		"an input of the parent of another type": {"{ properties: { path: { type: integer } } }", `{ id: a, child: api, action: get }`, `action get of kind api.example.com/Api: the input path of action show is integer, want string`},
		"an expression that always fails":        {"{}", `{ id: a, child: api, action: ping, with: { path: "${string(1 / 0)}" } }`, `division by zero`},
		"inputs to an action with none":          {"{}", `{ id: a, child: api, action: ping, with: { path: / } }`, `action ping of kind api.example.com/Api takes no inputs`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := install(t, site(tc.inputs, tc.call), nil)
			wantProblem(t, r.err, siteFile, tc.msg)
			if errs := asErrors(t, r.err); len(errs) != 1 || errs[0].Pos.Line != 19 {
				t.Errorf("problems = %v, want one on line 19, that of the call", errs)
			}
		})
	}
	for name, tc := range map[string]struct{ inputs, call string }{
		"a number of the parent for an integer":   {"{ properties: { path: { type: string }, limit: { type: number } } }", `{ id: a, child: api, action: get }`},
		"an input of the parent by the same name": {"{ properties: { path: { type: string } } }", `{ id: a, child: api, action: get }`},
		"a whole number for text":                 {"{ properties: { num: { type: integer } } }", `{ id: a, child: api, action: get, with: { path: "${inputs.num}" } }`},
		"inputs that come from the spec":          {"{}", `{ id: a, child: api, action: call, with: { any: 5 } }`},
		"a Secret for a sensitive input":          {"{}", `{ id: a, child: api, action: get, with: { path: /, key: { secret: a, key: b } } }`},
		"no inputs to an action with none":        {"{}", `{ id: a, child: api, action: ping, with: {} }`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mustInstall(t, site(tc.inputs, tc.call))
		})
	}
}

func TestTheInputsOfACallToASlotAreCheckedAgainstTheInterface(t *testing.T) {
	t.Parallel()
	r := install(t, stackFiles(siteChildren+"  actions: [{ name: tell, calls: [{ id: a, slot: notifier, action: send, with: { txt: hi } }] }]\n"), nil)
	wantProblem(t, r.err, siteFile, `action send of Interface notify.example.com/Notifier: unknown field "txt"; did you mean "text"?`)
}

func TestACompositionOfCompositionsIsCheckedAtEachLevel(t *testing.T) {
	t.Parallel()
	files := apiFiles(siteOf("{ baseUrl: x }"))
	files["pkgs/stack/defs/block.yaml"] = definition("stack.example.com", "Block", "blocks",
		"  owner: { compose: true }\n  compose: [{ id: site, template: { apiVersion: stack.example.com/v1, kind: Site, spec: { urll: x } } }]\n")
	r := install(t, files, nil)
	wantProblem(t, r.err, siteFile, `unknown field "baseUrl"`)
	wantProblem(t, r.err, "pkgs/stack/defs/block.yaml", `child site of kind stack.example.com/Site: unknown field "urll"; did you mean "url"?`)
}
