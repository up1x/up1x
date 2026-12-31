package catalog_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/yamlval"
)

// check checks the Package in pkgs/<name> of files alone.
func check(t *testing.T, files map[string]string, name string) (yamlval.Errors, error) {
	t.Helper()
	dir := filepath.Join(writeFiles(t, files), "pkgs", name)
	t.Chdir(dir)
	p, err := packages.LoadFile(t.Context(), ".", "")
	if err != nil {
		t.Fatal(err)
	}
	return catalog.Check(p, nil, nil)
}

func TestWhatOtherPackagesBringIsNotCheckedForAPackageAlone(t *testing.T) {
	const missing = "is checked only when a workspace installs them all"
	compose := siteChildren + "  composeStatus:\n    outputs: { url: \"${web.status.outputs.url}\" }\n" +
		"  actions:\n    - name: deploy\n      steps:\n        - { name: up, target: compose/web, action: deploy }\n"
	ownChildren := "  compose: []\n  actions:\n    - name: tell\n      steps:\n        - { name: a, target: \"${self.spec.notifier}\", action: send }\n" +
		"      outputs: { x: \"${steps.a.outputs.y}\" }\n"
	implements := definition("chat.example.com", "Room", "rooms", "  owner: { data: true }\n  implements: [{ interface: notify.example.com/v1, actions: { send: say } }]\n")
	for name, c := range map[string]struct {
		files map[string]string
		pkg   string
		want  string
	}{
		"objects of a dependency":    {snippetPackage("[web@^1.2]"), "snippet", "what uses web.example.com/WebApp of other Packages " + missing},
		"children and slots":         {stackFiles(compose), "stack", "what uses notify.example.com/v1, web.example.com/Database, web.example.com/Service of other"},
		"a call through a slot":      {stackFiles(ownChildren), "stack", "what uses notify.example.com/v1 of other"},
		"an Interface it implements": {map[string]string{"pkgs/chat/up1x-package.yaml": "package: { name: chat, version: 1.0.0 }\ndefinitions: [\"defs/*\"]\n", "pkgs/chat/defs/room.yaml": implements}, "chat", "what uses notify.example.com/v1 of other"},
	} {
		t.Run(name, func(t *testing.T) {
			warns, err := check(t, c.files, c.pkg)
			if err != nil || len(warns) != 1 || !has(warns, "up1x-package.yaml", c.want) {
				t.Errorf("Check = %v, %v; want one warning %q", warns, err, c.want)
			}
		})
	}
}

// readTraits are those of an action that only reads.
const readTraits = "{ effect: read, reversibility: reversible, idempotent: true, dryRun: false, privilege: user, runsPrograms: false }"

// resolver is a Composition body that implements an Interface whose action
// resolve writes. Its own has steps and says that it reads, which holds only
// if they do.
func resolver(children, steps string) string {
	return "  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { store: { type: string, x-up1x-ref: { interface: vault.example.com/v1 } } } } } }]\n" +
		"  implements: [{ interface: ask.example.com/v1 }]\n  compose: " + children + "\n  actions:\n" +
		"    - name: resolve\n      traits: " + readTraits + "\n      steps: " + steps + "\n"
}

func TestTheTraitsOfACompositionAloneAreNotGuessed(t *testing.T) {
	const (
		group  = "stack.example.com"
		remote = "[{ id: web, template: { apiVersion: web.example.com/v1, kind: Service } }]"
	)
	pkg := func(defs map[string]string) map[string]string {
		files := map[string]string{
			"pkgs/stack/up1x-package.yaml": pluginPackage("stack", "1.0.0", "{ kinds: [Own], actions: true }", ""),
			"pkgs/stack/bin/plugin":        "#!/bin/sh\n",
			"pkgs/stack/defs/asker.yaml": definition("ask.example.com", "Asker", "askers", "  abstract: true\n  versions: [{ name: v1, served: true, storage: true }]\n"+
				"  actions: [{ name: resolve, traits: "+userTraits+" }]\n"),
			"pkgs/stack/defs/own.yaml": definition(group, "Own", "owns", "  owner: { plugin: stack }\n  actions:\n"+
				"    - { name: look, traits: "+readTraits+" }\n    - { name: change, traits: "+userTraits+" }\n"),
		}
		for name, body := range defs {
			files["pkgs/stack/defs/"+name+".yaml"] = definition(group, strings.ToUpper(name[:1])+name[1:], name+"s", "  owner: { compose: true }\n"+body)
		}
		return files
	}
	own := func(kind string) string {
		return "[{ id: it, template: { apiVersion: " + group + "/v1, kind: " + kind + " } }]"
	}
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"a child of another Package": {pkg(map[string]string{"site": resolver(remote, "[{ name: a, target: compose/web, action: look }]")}), ""},
		"a slot of another Package":  {pkg(map[string]string{"site": resolver("[]", "[{ name: a, target: \"${self.spec.store}\", action: read }]")}), ""},
		"a child that has such a child": {pkg(map[string]string{
			"site":  resolver(own("Inner"), "[{ name: a, target: compose/it, action: look }]"),
			"inner": "  compose: " + remote + "\n  actions: [{ name: look, traits: " + readTraits + ", steps: [{ name: a, target: compose/web, action: look }] }]\n",
		}), ""},
		"its own child that reads":   {pkg(map[string]string{"site": resolver(own("Own"), "[{ name: a, target: compose/it, action: look }]")}), "has a lighter effect"},
		"its own child that changes": {pkg(map[string]string{"site": resolver(own("Own"), "[{ name: a, target: compose/it, action: change }]")}), ""},
		"a slot in another action": {pkg(map[string]string{"site": resolver(own("Own"), "[{ name: a, target: compose/it, action: look }]") +
			"    - { name: other, steps: [{ name: a, target: \"${self.spec.store}\", action: read }] }\n"}), "has a lighter effect"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := check(t, c.files, "stack")
			if c.want == "" {
				if err != nil {
					t.Errorf("Check: %v", err)
				}
				return
			}
			wantProblem(t, err, "defs/site.yaml", c.want)
		})
	}
}

func TestAPackageAloneIsCheckedAsInstallDoes(t *testing.T) {
	for name, c := range map[string]struct {
		files     map[string]string
		pkg, file string
		want      string
	}{
		"objects without a dependency": {snippetPackage("[]"), "snippet", "objects/blog.yaml", `no installed kind is named "web.example.com/WebApp"`},
		"a malformed dependency":       {snippetPackage("[web]"), "snippet", "up1x-package.yaml", "must be written <package>@<requirement>"},
		"a missing kind of its own":    {stackFiles("  compose:\n    - { id: a, template: { apiVersion: stack.example.com/v1, kind: Page } }\n"), "stack", "defs/site.yaml", `no installed kind is named "stack.example.com/Page"`},
		"a missing kernel Interface":   {stackFiles("  compose: []\n  implements: [{ interface: notify.up1x.dev/v9 }]\n"), "stack", "defs/site.yaml", "no installed Interface is notify.up1x.dev/v9"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := check(t, c.files, c.pkg)
			wantProblem(t, err, c.file, c.want)
		})
	}
}

func TestTraitsThatLeaveARiskOutAreWarnedOf(t *testing.T) {
	files := webPackage()
	files["pkgs/web/up1x-package.yaml"] = "package: { name: web, version: 1.2.0 }\ndefinitions: [\"defs/*.yaml\"]\n" +
		"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [WebApp], actions: true }, permissions: [exec, privileged] }\n"
	files["pkgs/web/defs/webapp.yaml"] = definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  actions:\n"+
		"    - { name: deploy, traits: { effect: write } }\n    - { name: stop }\n    - { name: show, traits: "+userTraits+" }\n"+
		"    - { name: all, orchestrates: true }\n")
	warns, err := check(t, files, "web")
	if err != nil || len(warns) != 3 || !has(warns, "defs/webapp.yaml", "the traits of action deploy do not say privilege, so it counts as root") ||
		!has(warns, "defs/webapp.yaml", "the traits of action deploy do not say whether it can be undone") ||
		!has(warns, "defs/webapp.yaml", "the traits of action deploy do not say runsPrograms, so it counts as true") {
		t.Errorf("Check = %v, %v; want three warnings, of deploy", warns, err)
	}
}
