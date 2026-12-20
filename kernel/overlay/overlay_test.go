package overlay_test

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/catalog"
	"github.com/up1x/up1x/kernel/manifest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/kernel/workspace"
	"github.com/up1x/up1x/kernel/yamlval"
)

// webPackage are the files of a Package that brings the kind WebApp in the
// group group, under pkgs/name.
func webPackage(name, group string) map[string]string {
	return map[string]string{
		"pkgs/" + name + "/up1x-package.yaml": "package: { name: " + name + ", version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/" + name + "/defs/webapp.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: webapps." + group + " }\nspec:\n" +
			"  group: " + group + "\n  names: { kind: WebApp, plural: webapps }\n  owner: { data: true }\n  shorthand: webapps\n" +
			"  versions: [{ name: v1, schema: { spec: { type: object, properties: { image: { type: string }, port: { type: integer }, replicas: { type: integer }, env: { type: object } } } } }]\n",
	}
}

// fixture is a loaded workspace.
type fixture struct {
	cat   *catalog.Catalog
	files *workspace.Files
	root  *os.Root
}

// load writes files under a new folder and loads the workspace in it and
// the Packages it lists.
func load(t *testing.T, files map[string]string) fixture {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		p := filepath.Join(top, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(top)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	ws, err := workspace.Load(root, "up1x.yaml")
	if err != nil {
		t.Fatalf("load the workspace: %v", err)
	}
	pkgs, err := packages.Load(t.Context(), &ws.Project, top, top, packages.Options{})
	if err != nil {
		t.Fatalf("load the Packages: %v", err)
	}
	cat, _, err := catalog.Install(&ws.Project, pkgs, nil)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	return fixture{cat: cat, files: ws, root: root}
}

// apply applies the Overlays of the root files and of the layer, when it
// is not empty, to the objects the root files declare.
func (f fixture) apply(t *testing.T, layer string) ([]overlay.Result, yamlval.Errors, error) {
	t.Helper()
	var layered []manifest.Manifest
	if layer != "" {
		var err error
		layered, err = workspace.LoadLayer(f.root, layer)
		if err != nil {
			t.Fatalf("LoadLayer: %v", err)
		}
	}
	set, err := overlay.New(f.cat, overlay.FromFiles(f.files, layered))
	if err != nil {
		return nil, nil, err
	}
	objs, err := f.cat.Resolve(f.files)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	list := make([]object.Object, len(objs))
	for i, m := range objs {
		list[i] = m.Object
	}
	return set.Apply(list)
}

// workspaceFile is an up1x.yaml with the web Package, the objects shop and
// blog, written in the short form, and more.
func workspaceFile(more string) string {
	return "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/web]\nwebapps:\n" + shopAndBlog + more
}

const shopAndBlog = "  shop: { image: shop, port: 8080, env: { A: a, B: b }, metadata: { labels: { env: prod, tier: web } } }\n" +
	"  blog: { image: blog, metadata: { labels: { env: dev } } }\n"

// overlayDoc is a document with an Overlay named name.
func overlayDoc(name, target, patch string) string {
	return "---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: " + name + " }\nspec:\n  target: " + target + "\n  patch: " + patch + "\n"
}

func files(more map[string]string) map[string]string {
	out := webPackage("web", "web.example.com")
	maps.Copy(out, more)
	return out
}

// byName returns the results by the name of their objects.
func byName(results []overlay.Result) map[string]overlay.Result {
	m := map[string]overlay.Result{}
	for _, r := range results {
		m[r.Object.Metadata.Name] = r
	}
	return m
}

func decodeMap(t *testing.T, text string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := value.Unmarshal([]byte(text), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestOverlayPatchesSpecLabelsAndAnnotations(t *testing.T) {
	t.Parallel()
	f := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("prod-port", "{ kind: WebApp, name: shop }", "{ spec: { port: 80, env: { B: null, C: c } }, metadata: { labels: { team: core }, annotations: { note: hi } } }"))}))
	results, warns, err := f.apply(t, "")
	if err != nil || warns != nil {
		t.Fatalf("Apply: %v, warnings %v", err, warns)
	}
	r := byName(results)
	shop := r["shop"]
	if diff := cmp.Diff(decodeMap(t, `{"image": "shop", "port": 80, "env": {"A": "a", "C": "c"}}`), shop.Object.Spec); diff != "" {
		t.Errorf("spec of shop (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(map[string]string{"env": "prod", "tier": "web", "team": "core"}, shop.Object.Metadata.Labels); diff != "" {
		t.Errorf("labels of shop (-want +got):\n%s", diff)
	}
	want := []overlay.Applied{{Name: "prod-port", Origin: overlay.OriginRootFile, Spec: []string{"env", "port"}, Labels: []string{"team"}, Annotations: []string{"note"}}}
	if diff := cmp.Diff(want, shop.Overlays); diff != "" {
		t.Errorf("Overlays of shop (-want +got):\n%s", diff)
	}
	if blog := r["blog"]; blog.Overlays != nil || blog.Object.Spec["port"] != nil {
		t.Errorf("blog was patched: %+v", blog)
	}
}

func TestOverlaysApplyInNameOrder(t *testing.T) {
	t.Parallel()
	f := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("b-port", "{ kind: WebApp, name: shop }", "{ spec: { port: 2 } }") +
			overlayDoc("a-port", "{ kind: WebApp, name: shop }", "{ spec: { port: 1 } }"))}))
	results, _, err := f.apply(t, "")
	if err != nil {
		t.Fatal(err)
	}
	shop := byName(results)["shop"]
	if got := shop.Object.Spec["port"]; got != json.Number("2") {
		t.Errorf("port = %v, want 2 from the Overlay whose name sorts last", got)
	}
	if shop.Overlays[0].Name != "a-port" || shop.Overlays[1].Name != "b-port" {
		t.Errorf("Overlays = %+v, want a-port then b-port", shop.Overlays)
	}
}

func TestLabelSelectorUsesDeclaredLabels(t *testing.T) {
	t.Parallel()
	// Overlay a adds tier: web to blog, and Overlay b selects tier: web. b
	// patches shop, which declares the label, and not blog, which only gets
	// it from a.
	f := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("a", "{ kind: WebApp, name: blog }", "{ metadata: { labels: { tier: web } } }") +
			overlayDoc("b", "{ kind: WebApp, labelSelector: { tier: web } }", "{ spec: { replicas: 3 } }"))}))
	results, _, err := f.apply(t, "")
	if err != nil {
		t.Fatal(err)
	}
	r := byName(results)
	if r["shop"].Object.Spec["replicas"] != json.Number("3") {
		t.Errorf("shop not patched by b: %v", r["shop"].Object.Spec)
	}
	if _, ok := r["blog"].Object.Spec["replicas"]; ok || r["blog"].Object.Metadata.Labels["tier"] != "web" {
		t.Errorf("blog = %+v, want the label tier from a and no patch from b", r["blog"].Object)
	}
}

func TestOverlaysOnlyAddLabels(t *testing.T) {
	t.Parallel()
	same := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("same", "{ kind: WebApp, name: shop }", "{ metadata: { labels: { env: prod } } }"))}))
	results, _, err := same.apply(t, "")
	if err != nil {
		t.Fatalf("same value: %v", err)
	}
	if got := byName(results)["shop"].Object.Metadata.Labels["env"]; got != "prod" {
		t.Errorf("env = %q", got)
	}

	other := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("other", "{ kind: WebApp, name: blog }", "{ metadata: { labels: { env: prod } } }"))}))
	_, _, err = other.apply(t, "")
	wantProblem(t, err, "up1x.yaml", `Overlay other would change label "env" of WebApp blog from "dev" to "prod"`)

	// The second Overlay sees the label the first one added.
	chained := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("a", "{ kind: WebApp, name: blog }", "{ metadata: { labels: { zone: eu } } }") +
			overlayDoc("b", "{ kind: WebApp, name: blog }", "{ metadata: { labels: { zone: us } } }"))}))
	_, _, err = chained.apply(t, "")
	wantProblem(t, err, "up1x.yaml", `Overlay b would change label "zone"`)
}

func TestOverlayTargetKinds(t *testing.T) {
	t.Parallel()
	two := files(webPackage("other", "other.example.com"))
	two["pkgs/other/defs/webapp.yaml"] = strings.Replace(two["pkgs/other/defs/webapp.yaml"], "shorthand: webapps", "shorthand: sites", 1)
	two["up1x.yaml"] = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/web, ./pkgs/other]\nwebapps:\n" + shopAndBlog +
		overlayDoc("ambiguous", "{ kind: WebApp, name: shop }", "{ spec: { port: 1 } }")
	f := load(t, two)
	_, _, err := f.apply(t, "")
	wantProblem(t, err, "up1x.yaml", "other.example.com/WebApp, web.example.com/WebApp")

	two["up1x.yaml"] = strings.Replace(two["up1x.yaml"], "kind: WebApp, name: shop", "kind: web.example.com/WebApp, name: shop", 1)
	f = load(t, two)
	if results, _, err := f.apply(t, ""); err != nil || byName(results)["shop"].Object.Spec["port"] != json.Number("1") {
		t.Errorf("with group/Kind: %v", err)
	}

	for _, kind := range []string{"Secret", "up1x.dev/Overlay", "Definition"} {
		f = load(t, files(map[string]string{"up1x.yaml": workspaceFile(
			overlayDoc("kernel", "{ kind: "+kind+", name: x }", "{ spec: {} }"))}))
		_, _, err = f.apply(t, "")
		wantProblem(t, err, "up1x.yaml", "a kernel kind; an Overlay patches objects of kinds from Packages only")
	}
}

func TestOverlayThatPatchesNothingIsAWarning(t *testing.T) {
	t.Parallel()
	f := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("missing", "{ kind: WebApp, name: wiki }", "{ spec: { port: 1 } }"))}))
	_, warns, err := f.apply(t, "")
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0].Msg, "Overlay missing patches nothing") || warns[0].Pos.File != "up1x.yaml" {
		t.Errorf("warnings = %v", warns)
	}
}

func TestLayerOverlaysApplyOnlyToTheActiveLayer(t *testing.T) {
	t.Parallel()
	f := load(t, files(map[string]string{
		"up1x.yaml":      workspaceFile("include: [\"conf/*.yaml\"]\n"),
		"conf/base.yaml": strings.TrimPrefix(overlayDoc("base", "{ kind: WebApp, name: shop }", "{ spec: { replicas: 1 } }"), "---\n"),
		"up1x.prod.yaml": strings.TrimPrefix(overlayDoc("prod", "{ kind: WebApp, name: shop }", "{ spec: { replicas: 5 } }"), "---\n"),
	}))
	results, _, err := f.apply(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := byName(results)["shop"].Object.Spec["replicas"]; got != json.Number("1") {
		t.Errorf("replicas without a layer = %v, want 1", got)
	}
	results, _, err = f.apply(t, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if got := byName(results)["shop"].Object.Spec["replicas"]; got != json.Number("5") {
		t.Errorf("replicas with layer prod = %v, want 5", got)
	}
}

func TestOverlayDeclaredInTheLayerAndTheRootFiles(t *testing.T) {
	t.Parallel()
	f := load(t, files(map[string]string{
		"up1x.yaml":      workspaceFile(overlayDoc("port", "{ kind: WebApp, name: shop }", "{ spec: { port: 1 } }")),
		"up1x.prod.yaml": strings.TrimPrefix(overlayDoc("port", "{ kind: WebApp, name: shop }", "{ spec: { port: 2 } }"), "---\n"),
	}))
	_, _, err := f.apply(t, "prod")
	wantProblem(t, err, "up1x.prod.yaml", "Overlay port is declared twice; it is first declared at up1x.yaml")
}

func TestOverlaysWrittenThroughTheAPI(t *testing.T) {
	t.Parallel()
	f := load(t, files(map[string]string{"up1x.yaml": workspaceFile("")}))
	api := object.Object{
		APIVersion: "up1x.dev/v1alpha1", Kind: "Overlay", Metadata: object.Meta{Name: "agent-port"},
		Spec: decodeMap(t, `{"target": {"kind": "WebApp", "name": "blog"}, "patch": {"metadata": {"labels": {"env": "prod"}}}}`),
	}
	set, err := overlay.New(f.cat, []overlay.Source{{Manifest: manifest.New(api, manifest.Source{}), Origin: overlay.OriginAPI}})
	if err != nil {
		t.Fatal(err)
	}
	objs, err := f.cat.Resolve(f.files)
	if err != nil {
		t.Fatal(err)
	}
	list := []object.Object{objs[0].Object, objs[1].Object}
	_, _, err = set.Apply(list)
	if err == nil || !strings.HasPrefix(err.Error(), `Overlay agent-port would change label "env"`) {
		t.Errorf("Apply error = %v, want the problem without a position", err)
	}
}

func TestApplyChangesNoInput(t *testing.T) {
	t.Parallel()
	f := load(t, files(map[string]string{"up1x.yaml": workspaceFile(
		overlayDoc("p", "{ kind: WebApp, name: shop }", "{ spec: { env: { A: z } }, metadata: { labels: { x: y } } }"))}))
	set, err := overlay.New(f.cat, overlay.FromFiles(f.files, nil))
	if err != nil {
		t.Fatal(err)
	}
	objs, err := f.cat.Resolve(f.files)
	if err != nil {
		t.Fatal(err)
	}
	list := []object.Object{objs[0].Object, objs[1].Object}
	before := []object.Object{copyOf(t, list[0]), copyOf(t, list[1])}
	if _, _, err := set.Apply(list); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(before, list); diff != "" {
		t.Errorf("Apply changed its input (-before +after):\n%s", diff)
	}
}

func copyOf(t *testing.T, obj object.Object) object.Object {
	t.Helper()
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	var out object.Object
	if err := value.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantProblem(t *testing.T, err error, file, msg string) {
	t.Helper()
	list, ok := errors.AsType[yamlval.Errors](err)
	if !ok {
		t.Fatalf("error %T is not a yamlval.Errors: %v", err, err)
	}
	for _, e := range list {
		if e.Pos.File == file && strings.Contains(e.Msg, msg) {
			return
		}
	}
	t.Errorf("problems:\n%v\nwant one in %s containing %q", list, file, msg)
}
