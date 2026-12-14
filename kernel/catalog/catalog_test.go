package catalog_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/userconfig"
)

func TestKernelKindsAreAlwaysInstalled(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, map[string]string{"up1x.yaml": workspaceFile("")})
	var names []string
	for _, k := range r.cat.Kinds() {
		if k.BuiltIn() {
			continue
		}
		if k.Origin != kinds.OriginKernel || k.APIVersion() != kinds.APIVersion {
			t.Errorf("kind %s: origin %s, apiVersion %s", k.Name(), k.Origin, k.APIVersion())
		}
		names = append(names, k.Names.Kind)
	}
	want := []string{"Project", "Package", "Definition", "Run", "Input", "Policy", "Role", "RoleBinding", "Secret", "Overlay", "Plugin"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("kernel kinds (-want +got):\n%s", diff)
	}
	for _, name := range []string{"Secret", "secret", "secrets", "up1x.dev/Secret"} {
		if k, err := r.cat.Lookup(name); err != nil || k.Name() != "up1x.dev/Secret" {
			t.Errorf("Lookup(%q) = %v, %v; want up1x.dev/Secret", name, k, err)
		}
	}
}

func TestLookupFindsKindsByEveryName(t *testing.T) {
	t.Parallel()
	r := mustInstall(t, with(webPackage(), map[string]string{"up1x.yaml": workspaceFile("", "web")}))
	for _, name := range []string{"WebApp", "web.example.com/WebApp", "webapp", "webapps", "wa"} {
		k, err := r.cat.Lookup(name)
		if err != nil || k.Name() != "web.example.com/WebApp" {
			t.Errorf("Lookup(%q) = %v, %v; want web.example.com/WebApp", name, k, err)
			continue
		}
		if k.Origin != kinds.OriginPackage || k.Package.Name() != "web" || k.APIVersion() != "web.example.com/v1" || k.Shorthand != "webapps" {
			t.Errorf("kind %s: origin %s, Package %s, apiVersion %s, shorthand %q", k.Name(), k.Origin, k.Package.Name(), k.APIVersion(), k.Shorthand)
		}
		if !strings.HasPrefix(k.SchemaDigest, "sha256:") || r.cat.OfficialSource(k.Package) {
			t.Errorf("kind %s: schema digest %q, official source %v", k.Name(), k.SchemaDigest, r.cat.OfficialSource(k.Package))
		}
	}
	if _, err := r.cat.Kind("webapp"); !errors.As(err, new(*catalog.NotFoundError)) {
		t.Errorf("Kind(webapp) error = %v; Kind takes a Kind or group/Kind only", err)
	}
	if _, err := r.cat.Lookup("Missing"); !errors.As(err, new(*catalog.NotFoundError)) {
		t.Errorf("Lookup(Missing) error = %v, want a NotFoundError", err)
	}
	if k, err := r.cat.ForObject("web.example.com/v1", "WebApp"); err != nil || k.Names.Kind != "WebApp" {
		t.Errorf("ForObject = %v, %v", k, err)
	}
	if _, err := r.cat.ForObject("web.example.com/v2", "WebApp"); err == nil || !strings.Contains(err.Error(), "installed version is v1") {
		t.Errorf("ForObject of another version = %v", err)
	}
}

func TestAmbiguousKindNamesTheCandidates(t *testing.T) {
	t.Parallel()
	files := with(webPackage(), map[string]string{
		"up1x.yaml":                    workspaceFile("", "web", "other"),
		"pkgs/other/up1x-package.yaml": pluginPackage("other", "1.0.0", "{ kinds: [WebApp] }", ""),
		"pkgs/other/bin/plugin":        "#!/bin/sh\n",
		"pkgs/other/defs/webapp.yaml":  definition("other.example.com", "WebApp", "webapps", "  owner: { plugin: other }\n"),
	})
	r := mustInstall(t, files)
	_, err := r.cat.Kind("WebApp")
	var amb *catalog.AmbiguousError
	if !errors.As(err, &amb) {
		t.Fatalf("Kind(WebApp) error = %v, want an AmbiguousError", err)
	}
	if diff := cmp.Diff([]string{"other.example.com/WebApp", "web.example.com/WebApp"}, amb.Candidates); diff != "" {
		t.Errorf("candidates (-want +got):\n%s", diff)
	}
	if k, err := r.cat.Kind("other.example.com/WebApp"); err != nil || k.Package.Name() != "other" {
		t.Errorf("Kind(other.example.com/WebApp) = %v, %v", k, err)
	}
}

func TestShorthandKeysThatAreReservedAreRejected(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"include", "license", "metadata"} {
		files := with(webPackage(), map[string]string{"up1x.yaml": workspaceFile("", "web")})
		files["pkgs/web/defs/webapp.yaml"] = strings.Replace(files["pkgs/web/defs/webapp.yaml"], "shorthand: webapps", "shorthand: "+key, 1)
		r := install(t, files, nil)
		wantProblem(t, r.err, "pkgs/web/defs/webapp.yaml", "reserved")
	}
}

func TestShorthandKeyClaimedTwiceStandsForNeither(t *testing.T) {
	t.Parallel()
	svc := func(name, group string) map[string]string {
		return map[string]string{
			"pkgs/" + name + "/up1x-package.yaml": pluginPackage(name, "1.0.0", "{ kinds: [Service] }", ""),
			"pkgs/" + name + "/bin/plugin":        "#!/bin/sh\n",
			"pkgs/" + name + "/defs/service.yaml": definition(group, "Service", "services", "  owner: { plugin: "+name+" }\n  shorthand: services\n"),
		}
	}
	files := with(with(svc("one", "one.example.com"), svc("two", "two.example.com")), map[string]string{
		"up1x.yaml": workspaceFile("services:\n  api: { image: x }\n", "one", "two"),
	})
	r := install(t, files, nil)
	if r.err != nil {
		t.Fatalf("Install: %v", r.err)
	}
	for _, f := range []string{"pkgs/one/defs/service.yaml", "pkgs/two/defs/service.yaml"} {
		if !has(r.warns, f, `shorthand key "services" is claimed by one.example.com/Service and two.example.com/Service`) {
			t.Errorf("warnings:\n%v\nwant one in %s", r.warns, f)
		}
	}
	if _, err := r.cat.Lookup("services"); !errors.As(err, new(*catalog.AmbiguousError)) {
		t.Errorf("Lookup(services) = %v, want an AmbiguousError", err)
	}
	_, err := r.cat.Resolve(r.files)
	wantProblem(t, err, "up1x.yaml", "write these objects as manifests")
}

func TestReservedGroupsNeedAnOfficialSource(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"up1x.yaml":                   workspaceFile("", "exec"),
		"pkgs/exec/up1x-package.yaml": pluginPackage("exec", "0.1.0-alpha.1", "{ kinds: [Tool] }", ""),
		"pkgs/exec/bin/plugin":        "#!/bin/sh\n",
		"pkgs/exec/defs/tool.yaml":    definition("exec.up1x.dev", "Tool", "tools", "  owner: { plugin: exec }\n"),
	}
	r := install(t, files, nil)
	wantProblem(t, r.err, "pkgs/exec/defs/tool.yaml", "dev.officialSources")

	official := func(top string) *userconfig.Config { return &userconfig.Config{OfficialSources: []string{top}} }
	r = install(t, files, official)
	if r.err != nil {
		t.Fatalf("Install with the working copy as an official source: %v", r.err)
	}
	if !has(r.warns, "pkgs/exec/up1x-package.yaml", "development mode for the official plugins") {
		t.Errorf("warnings:\n%v\nwant the development mode", r.warns)
	}
	if k, err := r.cat.Kind("exec.up1x.dev/Tool"); err != nil || !r.cat.OfficialSource(k.Package) {
		t.Errorf("the Package of exec.up1x.dev/Tool is not marked as accepted through an official source: %v", err)
	}

	elsewhere := func(string) *userconfig.Config { return &userconfig.Config{OfficialSources: []string{t.TempDir()}} }
	r = install(t, files, elsewhere)
	wantProblem(t, r.err, "pkgs/exec/defs/tool.yaml", "reserved for the official Packages")

	files["pkgs/exec/defs/tool.yaml"] = definition("up1x.dev", "Tool", "tools", "  owner: { plugin: exec }\n")
	r = install(t, files, official)
	wantProblem(t, r.err, "pkgs/exec/defs/tool.yaml", "group up1x.dev belongs to the kernel")
}
