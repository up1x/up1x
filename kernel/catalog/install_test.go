package catalog_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
)

// snippetPackage returns the files of the Package snippet, which brings a
// built-in object of the kind WebApp of the Package web and lists deps
// under dependencies.
func snippetPackage(deps string) map[string]string {
	return map[string]string{
		"pkgs/snippet/up1x-package.yaml": "package: { name: snippet, version: 1.0.0 }\ndependencies: " + deps + "\nobjects: [{ path: objects/*.yaml }]\n",
		"pkgs/snippet/objects/blog.yaml": "apiVersion: web.example.com/v1\nkind: WebApp\nmetadata: { name: blog }\nspec: { image: blog }\n",
	}
}

func TestDependenciesAreListedUnderPackages(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, deps, web, msg string
		listWeb              bool
	}{
		{"not listed", "[web@^1.2]", "1.2.0", "dependency web@^1.2 is not met: list a Package named web", false},
		{"matching version", "[web@^1.2]", "1.2.5", "", true},
		{"other version", "[web@^1.2]", "2.0.0", `dependency web@^1.2 is not met by "./pkgs/web"`, true},
		{"pre-release", "[web@^1.2]", "1.3.0-alpha.1", "pre-release", true},
		{"zero major, same minor", "[web@^0.1]", "0.1.4", "", true},
		{"zero major, next minor", "[web@^0.1]", "0.2.0", `dependency web@^0.1 is not met by "./pkgs/web"`, true},
		{"malformed", "[web]", "1.2.0", "must be written <package>@<requirement>", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := with(webPackage(), snippetPackage(tt.deps))
			files["pkgs/web/up1x-package.yaml"] = strings.Replace(files["pkgs/web/up1x-package.yaml"], "version: 1.2.0", "version: "+tt.web, 1)
			names := []string{"snippet"}
			if tt.listWeb {
				names = append(names, "web")
			}
			files["up1x.yaml"] = workspaceFile("", names...)
			r := install(t, files, nil)
			if tt.msg == "" {
				if r.err != nil {
					t.Errorf("Install: %v", r.err)
				}
				return
			}
			wantProblem(t, r.err, "pkgs/snippet/up1x-package.yaml", tt.msg)
		})
	}
}

func TestBuiltInObjectsAreOfOwnOrDependencyKinds(t *testing.T) {
	t.Parallel()
	files := with(with(webPackage(), snippetPackage("[]")), map[string]string{"up1x.yaml": workspaceFile("", "web", "snippet")})
	r := install(t, files, nil)
	wantProblem(t, r.err, "pkgs/snippet/objects/blog.yaml", `which Package "snippet" does not depend on`)

	files["pkgs/snippet/objects/blog.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: token }\nspec: { keys: [a] }\n"
	r = install(t, files, nil)
	wantProblem(t, r.err, "pkgs/snippet/objects/blog.yaml", "never Secret objects")

	files["pkgs/snippet/objects/blog.yaml"] = "apiVersion: web.example.com/v2\nkind: WebApp\nmetadata: { name: blog }\n"
	r = install(t, files, nil)
	wantProblem(t, r.err, "pkgs/snippet/objects/blog.yaml", "version v2 of kind web.example.com/WebApp is not installed")

	files = with(webPackage(), map[string]string{
		"up1x.yaml":                     workspaceFile("", "web"),
		"pkgs/web/up1x-package.yaml":    pluginPackage("web", "1.2.0", "{ kinds: [WebApp], actions: true }", "objects: [{ path: objects/*.yaml }]\n"),
		"pkgs/web/objects/default.yaml": "apiVersion: web.example.com/v1\nkind: WebApp\nmetadata: { name: default }\n",
	})
	mustInstall(t, files)
}

func TestPackageNamesAndGroupsBelongToOnePackage(t *testing.T) {
	t.Parallel()
	files := with(webPackage(), map[string]string{
		"up1x.yaml":                   workspaceFile("", "web", "copy"),
		"pkgs/copy/up1x-package.yaml": pluginPackage("web", "1.0.0", "{}", ""),
		"pkgs/copy/bin/plugin":        "#!/bin/sh\n",
		"pkgs/copy/defs/.keep.yaml":   "",
	})
	r := install(t, files, nil)
	wantProblem(t, r.err, "pkgs/copy/up1x-package.yaml", `Package "web" is listed twice: as "./pkgs/web" and as "./pkgs/copy"`)

	files = with(webPackage(), map[string]string{
		"up1x.yaml":                    workspaceFile("", "web", "other"),
		"pkgs/other/up1x-package.yaml": pluginPackage("other", "1.0.0", "{ kinds: [Site] }", ""),
		"pkgs/other/bin/plugin":        "#!/bin/sh\n",
		"pkgs/other/defs/site.yaml":    definition("web.example.com", "Site", "sites", "  owner: { plugin: other }\n"),
	})
	r = install(t, files, nil)
	wantProblem(t, r.err, "pkgs/other/defs/site.yaml", `group web.example.com belongs to Package "web"`)

	files = webWith(definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  actions: [{ name: deploy, traits: "+userTraits+" }]\n"))
	files["pkgs/web/defs/again.yaml"] = definition("web.example.com", "WebApp", "apps", "  owner: { plugin: web }\n")
	r = install(t, files, nil)
	wantProblem(t, r.err, "pkgs/web/defs/webapp.yaml", "kind web.example.com/WebApp is declared twice")
}

func TestToolsAreWrittenShortOrLong(t *testing.T) {
	t.Parallel()
	files := with(webPackage(), map[string]string{"up1x.yaml": workspaceFile("", "web")})
	files["pkgs/web/up1x-package.yaml"] += "tools:\n  - git\n  - docker@>=24\n  - { name: go, version: \">=1.27\", versionArgs: [version] }\n"
	r := install(t, files, nil)
	if r.err != nil {
		t.Fatal(r.err)
	}
	var got []kinds.Tool
	for _, k := range r.cat.Kinds() {
		if k.Package != nil {
			got = k.Package.Spec.Tools
		}
	}
	want := []kinds.Tool{{Name: "git"}, {Name: "docker", Version: ">=24"}, {Name: "go", Version: ">=1.27", VersionArgs: []string{"version"}}}
	if d := cmp.Diff(want, got); d != "" {
		t.Errorf("tools (-want +got):\n%s", d)
	}
}

func TestToolsNeedAProgramNameAndAValidRequirement(t *testing.T) {
	t.Parallel()
	tests := []struct{ tool, msg string }{
		{"./bin/docker", "without / or @"},
		{"{ name: \"a@b\" }", "without / or @"},
		{"docker@>=x", "tool docker: parse requirement"},
	}
	for _, tt := range tests {
		files := with(webPackage(), map[string]string{"up1x.yaml": workspaceFile("", "web")})
		files["pkgs/web/up1x-package.yaml"] += "tools: [" + tt.tool + "]\n"
		r := install(t, files, nil)
		wantProblem(t, r.err, "pkgs/web/up1x-package.yaml", tt.msg)
	}
}

func TestRootTraitsOnlyMakeActionsHeavier(t *testing.T) {
	t.Parallel()
	agentic := definition("web.example.com", "WebApp", "webapps", "  owner: { plugin: web }\n  actions:\n    - { name: deploy, traits: "+userTraits+" }\n    - { name: assist, agentic: true, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user } }\n")
	tests := []struct {
		name, traits, msg string
	}{
		{"heavier", "{ kind: WebApp, action: deploy, set: { reversibility: irreversible, privilege: root, agentic: true } }", ""},
		{"by group", "{ kind: web.example.com/WebApp, action: deploy, set: { dryRun: false } }", ""},
		{"lighter effect", "{ kind: WebApp, action: deploy, set: { effect: read } }", "effect of action deploy of web.example.com/WebApp is lighter"},
		{"lighter idempotent", "{ kind: WebApp, action: assist, set: { idempotent: true, effect: write } }", ""},
		{"programs that it runs", "{ kind: WebApp, action: deploy, set: { runsPrograms: true } }", ""},
		{"lighter runsPrograms", "{ kind: WebApp, action: assist, set: { runsPrograms: false } }", "runsPrograms of action assist of web.example.com/WebApp is lighter"},
		{"missing action", "{ kind: WebApp, action: purge, set: { effect: write } }", `has no action "purge"`},
		{"missing kind", "{ kind: Tool, action: purge, set: { effect: write } }", `no installed kind is named "Tool"`},
		{"agentic taken away", "{ kind: WebApp, action: assist, set: { agentic: false } }", "never take it away"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := webWith(agentic)
			files["up1x.yaml"] = workspaceFile("traits: ["+tt.traits+"]\n", "web")
			r := install(t, files, nil)
			if tt.msg == "" {
				if r.err != nil {
					t.Errorf("Install: %v", r.err)
				}
				return
			}
			wantProblem(t, r.err, "up1x.yaml", tt.msg)
		})
	}
}

func TestResolveTurnsShorthandsIntoObjects(t *testing.T) {
	t.Parallel()
	files := with(webPackage(), map[string]string{
		"up1x.yaml": workspaceFile("webapps:\n  shop:\n    image: shop:2\n    metadata: { labels: { env: prod } }\n---\n"+
			"apiVersion: web.example.com/v1\nkind: WebApp\nmetadata: { name: blog }\nspec: { image: blog }\n---\n"+
			"apiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: token }\nspec: { keys: [a] }\n", "web"),
	})
	r := mustInstall(t, files)
	objs, err := r.cat.Resolve(r.files)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	var got []string
	for _, m := range objs {
		got = append(got, m.Object.APIVersion+" "+m.Object.Kind+" "+m.Object.Metadata.Name)
	}
	if diff := cmp.Diff([]string{"web.example.com/v1 WebApp shop", "web.example.com/v1 WebApp blog"}, got); diff != "" {
		t.Errorf("objects (-want +got):\n%s", diff)
	}
	shop := objs[0]
	if shop.Object.Metadata.Labels["env"] != "prod" || shop.Object.Spec["image"] != "shop:2" {
		t.Errorf("shop = %+v", shop.Object)
	}
	if pos := shop.Position("/spec/image"); pos.Line != 6 {
		t.Errorf("position of the image of shop = %v, want line 6", pos)
	}
}

func TestResolveRejects(t *testing.T) {
	t.Parallel()
	interfaceDef := definition("web.example.com", "Notifier", "notifiers", "  abstract: true\n")
	tests := []struct {
		name, more, msg string
	}{
		{"unclaimed key", "services:\n  api: { image: x }\n", `no installed kind claims the shorthand key "services"`},
		{"unknown kind", "---\napiVersion: web.example.com/v1\nkind: Site\nmetadata: { name: x }\n", `no installed kind is named "web.example.com/Site"`},
		{"unknown version", "---\napiVersion: web.example.com/v1beta1\nkind: WebApp\nmetadata: { name: x }\n", "version v1beta1 of kind web.example.com/WebApp is not installed"},
		{"interface", "---\napiVersion: web.example.com/v1\nkind: Notifier\nmetadata: { name: x }\n", "Interface, which has no objects of its own"},
		{"declared twice", "webapps:\n  shop: { image: x }\n---\napiVersion: web.example.com/v1\nkind: WebApp\nmetadata: { name: shop }\n", "WebApp shop is declared twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			files := with(webPackage(), map[string]string{"up1x.yaml": workspaceFile(tt.more, "web"), "pkgs/web/defs/notifier.yaml": interfaceDef})
			r := mustInstall(t, files)
			_, err := r.cat.Resolve(r.files)
			wantProblem(t, err, "up1x.yaml", tt.msg)
		})
	}
}
