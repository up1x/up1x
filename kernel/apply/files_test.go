package apply_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// bundleDefinitions are a Composition Bundle whose Db reads the file that
// the Bundle names, and a Composition Relay whose App reads a folder that
// its Db gives as an output.
const bundleDefinitions = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: bundles.svc.example.com }
spec:
  group: svc.example.com
  names: { kind: Bundle, plural: bundles, singular: bundle }
  owner: { compose: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema: { spec: { type: object, properties: { page: { type: string } } } }
  compose:
    - id: db
      template: { apiVersion: svc.example.com/v1, kind: Db, spec: { page: "${self.spec.page}" } }
`

const relayDefinition = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: relays.svc.example.com }
spec:
  group: svc.example.com
  names: { kind: Relay, plural: relays, singular: relay }
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true }]
  compose:
    - id: db
      template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} }
    - id: web
      template: { apiVersion: svc.example.com/v1, kind: App, spec: { site: "${db.status.outputs.dir}" } }
`

// fileSvcFiles are svcFiles whose Db and App hold a file, page, and a
// folder, site, with the Compositions Bundle and Relay.
func fileSvcFiles() map[string]string {
	f := svcFiles()
	field := "            test: { type: object, additionalProperties: true }\n"
	for _, def := range []string{"pkgs/svc/defs/db.yaml", "pkgs/svc/defs/app.yaml"} {
		f[def] = strings.Replace(f[def], field, field+
			"            page: { type: string, format: up1x-file }\n            site: { type: string, format: up1x-dir }\n", 1)
	}
	f["pkgs/svc/defs/bundle.yaml"] = bundleDefinitions
	f["pkgs/svc/defs/relay.yaml"] = relayDefinition
	return f
}

// files writes content into the workspace of the store of e, by slash
// path; an empty content removes the file.
func (e *lcEnv) files(content map[string]string) {
	e.t.Helper()
	for p, c := range content {
		full := filepath.Join(e.store.Workspace(), filepath.FromSlash(p))
		if c == "" {
			if err := os.RemoveAll(full); err != nil {
				e.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
}

func (e *lcEnv) generation(obj object.Object) int64 {
	e.t.Helper()
	rec, ok := e.lookup(obj)
	if !ok {
		e.t.Fatalf("%s %s is gone", obj.Kind, obj.Metadata.Name)
	}
	return rec.Object.Metadata.Generation
}

func TestAnObjectWhoseFolderIsGoneIsStillDeletedThroughARun(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	e.files(map[string]string{"site/a": "a"})
	db := e.object("Db", "d1", `{"site": "site"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{db}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	e.files(map[string]string{"site": ""})
	res, err := e.delete(db)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(res.Runs) != 1 {
		t.Errorf("delete made Runs %v, want one", res.Runs)
	}
}

func TestOutputsThatChangeDoNotReadFilesChangedSinceTheApply(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	e.files(map[string]string{"p.txt": "one"})
	db := e.object("Db", "d1", `{}`)
	app := e.object("App", "a1", `{"db": "db/d1", "page": "p.txt"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{db, app}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	before := e.generation(app)
	for i, change := range []string{"two", ""} {
		e.files(map[string]string{"p.txt": change})
		err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
			rec, err := tx.Get(e.t.Context(), db.Key())
			if err != nil {
				return err
			}
			rec.Object.Status = map[string]any{"outputs": map[string]any{"host": strings.Repeat("h", i+1)}}
			if _, err := tx.Update(e.t.Context(), rec, nil); err != nil {
				return err
			}
			s := &apply.Settler{Catalog: e.cat, Project: e.applier.Project, Policies: e.applier.Policies}
			_, err = s.OutputsChanged(e.t.Context(), tx, rec.Object.Key())
			return err
		})
		if err != nil {
			t.Fatalf("outputs changed after the file became %q: %v", change, err)
		}
		if g := e.generation(app); g != before {
			t.Errorf("after the file became %q the generation is %d, want %d", change, g, before)
		}
	}
}

func TestOneByteOfTheFileOfAChildConvergesItsParentOnce(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	e.files(map[string]string{"p.txt": "one"})
	bundle := e.object("Bundle", "shop", `{"page": "p.txt"}`)
	e.converge(bundle)
	gen, runs := e.generation(bundle), len(e.runs(bundle, run.LifecycleConverge))
	e.files(map[string]string{"p.txt": "onf"})
	e.converge(bundle)
	if g := e.generation(bundle); g != gen+1 {
		t.Errorf("generation = %d, want %d", g, gen+1)
	}
	if n := len(e.runs(bundle, run.LifecycleConverge)); n != runs+1 {
		t.Errorf("%d converges, want %d", n, runs+1)
	}
}

func TestAChildWhoseFileChangedSinceItsConvergeIsDeleted(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	e.files(map[string]string{"p.txt": "one", "q.txt": "two"})
	e.converge(e.object("Bundle", "shop", `{"page": "p.txt"}`))
	e.files(map[string]string{"p.txt": "", "q.txt": "three"})
	bundle := e.object("Bundle", "shop", `{"page": "q.txt"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{bundle}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	res, err := e.delete(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if c := e.settled(res.Runs[0]); c.Status.Phase != kinds.PhaseSucceeded {
		t.Errorf("delete = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
}

func TestAPathFromTheOutputsOfAChildIsRefused(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	_, err := e.try(apply.Request{Objects: []object.Object{e.object("Relay", "r1", `{}`)}})
	if err == nil || !strings.Contains(err.Error(), "the path of a file or folder is read when the spec is applied") {
		t.Errorf("apply = %v, want the path refused", err)
	}
}

func TestAnObjectPrunedWithItsFolderIsDeletedThroughARun(t *testing.T) {
	f := wsFiles(devEntry + "---\napiVersion: dev.example.com/v1\nkind: Host\nmetadata: { name: web }\nspec: { image: web, site: site }\n")
	f["pkgs/dev/defs/host.yaml"] = strings.Replace(f["pkgs/dev/defs/host.yaml"], "            workdir: { type: string }\n",
		"            workdir: { type: string }\n            site: { type: string, format: up1x-dir }\n", 1)
	f["site/index.html"] = "i"
	e := newWorkspace(t, f)
	if err := e.store.SetWorkspace(t.Context(), e.dir); err != nil {
		t.Fatal(err)
	}
	e.trust()
	e.apply(apply.WorkspaceRequest{})
	// The manifest and the folder go together.
	e.write("up1x.yaml", devEntry)
	if err := os.RemoveAll(filepath.Join(e.dir, "site")); err != nil {
		t.Fatal(err)
	}
	res := e.apply(apply.WorkspaceRequest{})
	if len(res.Prune) != 1 || res.Prune[0].Target.Name != "web" || len(pruneRuns(res)) != 1 {
		t.Errorf("prune = %+v, Runs %v, want web pruned through one Run", res.Prune, res.Runs)
	}
}

func TestAnObjectThatWaitsForOutputsConvergesWithTheFilesOfItsApply(t *testing.T) {
	t.Parallel()
	f := fileSvcFiles()
	// A Bundle whose host waits, and whose Db reads the file it names.
	f["pkgs/svc/defs/bundle.yaml"] = strings.Replace(f["pkgs/svc/defs/bundle.yaml"], "page: { type: string }", "page: { type: string }, host: { type: string }", 1)
	e := newLifecycleEnvWith(t, f)
	e.files(map[string]string{"p.txt": "one", "site/a": "a"})
	db := e.object("Db", "d1", `{"test": {"do": "status", "status": {"outputs": {"host": "db.local"}}}}`)
	app := e.object("App", "a1", `{"host": "${refs['db/d1'].status.outputs.host}", "page": "p.txt", "site": "site"}`)
	bundle := e.object("Bundle", "b1", `{"host": "${refs['db/d1'].status.outputs.host}", "page": "p.txt"}`)
	e.apply(db, app, bundle)
	// What the workspace holds after the apply is not read again.
	e.files(map[string]string{"p.txt": "", "site": ""})
	for _, obj := range []object.Object{app, bundle} {
		e.eventually(obj.Kind+" to converge", func() bool {
			rec, ok := e.lookup(obj)
			return ok && run.ConvergedGeneration(rec) > 0
		})
	}
}

func TestAPathThatATemplateGivesIsRefusedWhileTheObjectWaits(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, fileSvcFiles())
	db := e.object("Db", "d1", `{}`)
	app := e.object("App", "a1", `{"page": "${refs['db/d1'].status.outputs.host}"}`)
	_, err := e.try(apply.Request{Objects: []object.Object{db, app}, SaveOnly: true})
	if err == nil || !strings.Contains(err.Error(), "/spec/page: the path of a file or folder is read when the spec is applied") {
		t.Errorf("apply = %v, want the path refused", err)
	}
}
