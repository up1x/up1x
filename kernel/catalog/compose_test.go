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
	with, err := deploy.Calls[1].With.Eval(vars, expr.Attribute{"calls", "up", "outputs"})
	if err != nil {
		t.Fatal(err)
	}
	attrs, unknown := expr.Unknown(with.(map[string]any)["text"])
	if !unknown || !cmp.Equal(attrs, []string{"calls.up.outputs"}) {
		t.Errorf("text = %v, want a value not known yet that depends on calls.up.outputs", with)
	}
	vars["calls"] = map[string]any{"up": map[string]any{"outputs": map[string]any{"url": "http://shop"}}}
	with, err = deploy.Calls[1].With.Eval(vars)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(map[string]any{"text": "shop at http://shop"}, with); diff != "" {
		t.Errorf("with once up has run (-want +got):\n%s", diff)
	}
	out, err := deploy.Outputs.Eval(vars)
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
		"traits: "+userTraits+", traitsWhen: [{ if: \"has(self.spec.host)\", set: { runsPrograms: true } }] }", 1)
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
