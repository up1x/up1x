package catalog_test

import (
	"strings"
	"testing"
)

// defFile is the Definition file of the Package web.
const defFile = "pkgs/web/defs/webapp.yaml"

// webWith returns the files of a workspace that uses the Package web whose
// Definition is def.
func webWith(def string) map[string]string {
	return with(webPackage(), map[string]string{"up1x.yaml": workspaceFile("", "web"), defFile: def})
}

func TestDefinitionRules(t *testing.T) {
	t.Parallel()
	webapp := func(body string) string { return definition("web.example.com", "WebApp", "webapps", body) }
	tests := []struct {
		name, def, file, msg string
	}{
		{"data with actions", webapp("  owner: { data: true }\n  actions: [{ name: ping, traits: " + userTraits + " }]\n"), defFile, "a data Definition has no actions"},
		{"data with a status schema", webapp("  owner: { data: true }\n  versions: [{ name: v1, schema: { status: { type: object } } }]\n"), defFile, "no status schema"},
		{"data with lifecycle", webapp("  owner: { data: true }\n  lifecycle: { delete: x }\n"), defFile, "a data Definition has no lifecycle"},
		{"interface with an owner", webapp("  abstract: true\n  owner: { plugin: web }\n"), defFile, "an Interface has no owner"},
		{"interface with lifecycle", webapp("  abstract: true\n  lifecycle: { converge: x }\n"), defFile, "an Interface has no lifecycle"},
		{"interface with implements", webapp("  abstract: true\n  implements: [{ interface: notify.example.com/v1 }]\n"), defFile, "an Interface has no implements"},
		{"interface action with compensate", webapp("  abstract: true\n  actions: [{ name: send, compensate: undo }]\n"), defFile, "an action of an Interface has no compensate"},
		{"interface version", webapp("  abstract: true\n  versions: [{ name: v1alpha1 }]\n"), defFile, "major version only"},
		{"concrete without owner", webapp(""), defFile, "exactly one owner"},
		{"two owners", webapp("  owner: { plugin: web, data: true }\n"), defFile, "this one has 2"},
		{"name", strings.Replace(webapp("  owner: { plugin: web }\n"), "name: webapps.web.example.com", "name: wa.web.example.com", 1), defFile, `<plural>.<group>, here "webapps.web.example.com"`},
		{"owner is another plugin", webapp("  owner: { plugin: other }\n"), defFile, `owner.plugin is "other"`},
		{"default action", webapp("  owner: { plugin: web }\n  defaultAction: deploy\n"), defFile, "defaultAction names no action"},
		{"lifecycle action", webapp("  owner: { plugin: web }\n  lifecycle: { delete: remove }\n"), defFile, "lifecycle.delete names no action"},
		{"compensable without compensate", webapp("  owner: { plugin: web }\n  actions: [{ name: deploy, traits: { effect: write, reversibility: compensable, privilege: user } }]\n"), defFile, "names the action that compensates it"},
		{"irreversible compensation", webapp("  owner: { plugin: web }\n  actions:\n    - { name: deploy, compensate: undo, traits: { reversibility: compensable, privilege: user } }\n    - { name: undo, traits: { privilege: user } }\n"), defFile, `action "undo", which compensates "deploy", is irreversible`},
		{"action named twice", webapp("  owner: { plugin: web }\n  actions: [{ name: a, traits: " + userTraits + " }, { name: a, traits: " + userTraits + " }]\n"), defFile, `action "a" is declared twice`},
		{"orchestrating action of a Composition", webapp("  owner: { compose: true }\n  actions: [{ name: run, orchestrates: true, traits: " + userTraits + " }]\n"), defFile, "of a Composition orchestrates"},
		{"invalid schema", webapp("  owner: { plugin: web }\n  versions: [{ name: v1, schema: { spec: { type: object, propertes: {} } } }]\n"), defFile, "unknown keyword"},
		{"metadata in the spec", webapp("  owner: { plugin: web }\n  versions: [{ name: v1, schema: { spec: { allOf: [{ properties: { metadata: { type: object } } }] } } }]\n"), defFile, "no member named metadata"},
		{"file format in the status", webapp("  owner: { plugin: web }\n  versions: [{ name: v1, schema: { status: { type: object, properties: { conf: { type: string, format: up1x-file } } } } }]\n"), defFile, "format up1x-file is not supported yet outside the spec"},
		{"folder format in inputs", webapp("  owner: { plugin: web }\n  actions: [{ name: deploy, inputs: { properties: { dir: { format: up1x-dir } } }, traits: " + userTraits + " }]\n"), defFile, "format up1x-dir is not supported yet"},
		{"names", strings.Replace(webapp("  owner: { plugin: web }\n"), "plural: webapps", "plural: Web_Apps", 1), defFile, "lowercase"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := install(t, webWith(tt.def), nil)
			wantProblem(t, r.err, tt.file, tt.msg)
		})
	}
}

func TestValidKindsOfEveryOwnerAreInstalled(t *testing.T) {
	t.Parallel()
	files := with(webPackage(), map[string]string{
		"up1x.yaml":                 workspaceFile("", "web"),
		"pkgs/web/defs/person.yaml": definition("web.example.com", "Person", "people", "  owner: { data: true }\n  shorthand: people\n"),
		"pkgs/web/defs/pager.yaml": definition("web.example.com", "Pager", "pagers",
			"  abstract: true\n  actions: [{ name: send, description: Sends a message, inputs: { properties: { text: { type: string } } }, traits: "+userTraits+" }]\n"),
		"pkgs/web/defs/stack.yaml": definition("web.example.com", "Stack", "stacks", "  owner: { compose: true }\n"),
		"pkgs/web/defs/flow.yaml":  definition("web.example.com", "Flow", "flows", "  owner: { plugin: web }\n  actions: [{ name: run, orchestrates: true }]\n"),
	})
	r := mustInstall(t, files)
	for _, name := range []string{"Person", "Pager", "Stack", "WebApp", "Flow"} {
		if _, err := r.cat.Kind(name); err != nil {
			t.Errorf("Kind(%s): %v", name, err)
		}
	}
	if k, _ := r.cat.Kind("Pager"); k == nil || !k.Abstract() || k.Schema == nil {
		t.Errorf("Pager = %+v, want an Interface with a schema", k)
	}
}

func TestPluginOwnsOnlyTheKindsOfItsPackage(t *testing.T) {
	t.Parallel()
	files := webWith(definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  actions: [{ name: deploy, traits: "+userTraits+" }]\n"))
	files["pkgs/web/up1x-package.yaml"] = pluginPackage("web", "1.2.0", "{ kinds: [WebApp, Service], controllers: [other.example.com/WebApp], sources: [Feed] }", "")
	r := install(t, files, nil)
	wantProblem(t, r.err, "pkgs/web/up1x-package.yaml", `roles.kinds names "Service"`)
	wantProblem(t, r.err, "pkgs/web/up1x-package.yaml", `roles.controllers names "other.example.com/WebApp"`)
	wantProblem(t, r.err, "pkgs/web/up1x-package.yaml", `roles.sources names "Feed"`)
	wantProblem(t, r.err, "pkgs/web/up1x-package.yaml", "roles.actions must be true")

	// A kind of another Package is not the plugin's to own.
	files = with(webWith(definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n")), map[string]string{
		"up1x.yaml":                    workspaceFile("", "web", "other"),
		"pkgs/other/up1x-package.yaml": pluginPackage("other", "1.0.0", "{ kinds: [Site] }", ""),
		"pkgs/other/bin/plugin":        "#!/bin/sh\n",
		"pkgs/other/defs/site.yaml":    definition("other.example.com", "Site", "sites", "  owner: { plugin: other }\n"),
	})
	files["pkgs/web/up1x-package.yaml"] = pluginPackage("web", "1.2.0", "{ kinds: [WebApp, Site, other.example.com/Site] }", "")
	r = install(t, files, nil)
	wantProblem(t, r.err, "pkgs/web/up1x-package.yaml", `roles.kinds names "Site"`)
	wantProblem(t, r.err, "pkgs/web/up1x-package.yaml", `roles.kinds names "other.example.com/Site"`)

	files = webWith(definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n"))
	files["pkgs/web/up1x-package.yaml"] = "package: { name: web, version: 1.2.0 }\ndefinitions: [\"defs/*.yaml\"]\n"
	r = install(t, files, nil)
	wantProblem(t, r.err, defFile, `Package "web" has no plugin`)
}

func TestPluginThatCanRunAsRootNeedsPrivileged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, actions, msg string
	}{
		{"no traits", "[{ name: deploy }]", "since privilege is root unless its traits say user"},
		{"traits without privilege", "[{ name: deploy, traits: { effect: read } }]", "since privilege is root unless its traits say user"},
		{"traitsWhen", `[{ name: deploy, traits: ` + userTraits + `, traitsWhen: [{ when: "self.spec.image == 'root'", set: { privilege: root } }] }]`, "runs as root when this condition holds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := install(t, webWith(definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  actions: "+tt.actions+"\n")), nil)
			wantProblem(t, r.err, defFile, tt.msg)

			files := webWith(definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  actions: "+tt.actions+"\n"))
			files["pkgs/web/up1x-package.yaml"] = strings.Replace(files["pkgs/web/up1x-package.yaml"], "permissions: [exec]", "permissions: [exec, privileged]", 1)
			if r := install(t, files, nil); r.err != nil {
				t.Errorf("with the permission privileged: %v", r.err)
			}
		})
	}
	// A Composition runs nothing as root itself.
	files := webWith(definition("web.example.com", "WebApp", "webapps", "  owner: { compose: true }\n  actions: [{ name: deploy }]\n"))
	files["pkgs/web/up1x-package.yaml"] = pluginPackage("web", "1.2.0", "{}", "")
	r := install(t, files, nil)
	if r.err != nil {
		t.Errorf("Composition action without traits: %v", r.err)
	}
}
