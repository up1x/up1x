package run_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// fileEnv runs Machines whose spec holds a file (page), a folder (site) and
// a reference to another Machine (other), in a workspace that holds
// content. The workspace is the folder of the store.
func fileEnv(t *testing.T, content map[string]string) (*execEnv, *apply.Applier) {
	t.Helper()
	f := machineFiles()
	def := "pkgs/machines/defs/machine.yaml"
	f[def] = strings.Replace(f[def], "properties: { size: { type: integer } }",
		"properties: { size: { type: integer }, page: { type: string, format: up1x-file }, site: { type: string, format: up1x-dir },"+
			" other: { type: string, x-up1x-ref: { kind: machines.example.com/Machine } } }", 1)
	e := newExecEnvWith(t, execSetup{files: f, kinds: []string{"Machine"}, actions: execActionNames, storeClock: true})
	e.files(content)
	return e, &apply.Applier{Store: e.store, Catalog: e.ws.Catalog, Project: render.Project{Name: "shop"}, Policies: e.set}
}

// files writes content into the workspace, by slash path.
func (e *execEnv) files(content map[string]string) {
	e.t.Helper()
	for p, c := range content {
		full := filepath.Join(e.storeDir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
}

// applyMachine applies the Machine name with spec, saving it only unless
// converge is set.
func (e *execEnv) applyMachine(a *apply.Applier, name, spec string, converge bool) (*apply.Result, error) {
	e.t.Helper()
	obj := kerneltest.Object(e.t, e.ws.Catalog, "machines.example.com/Machine", name, spec)
	obj.Metadata.UID = ""
	return a.Apply(e.t.Context(), apply.Request{Objects: []object.Object{obj}, FieldManager: "cli", Principal: principal.User("budi"), Surface: principal.CLI, SaveOnly: !converge})
}

func (e *execEnv) mustApplyMachine(a *apply.Applier, name, spec string) store.Record {
	e.t.Helper()
	if _, err := e.applyMachine(a, name, spec, false); err != nil {
		e.t.Fatal(err)
	}
	return e.objectRecord(object.Key{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: name})
}

func hexSum(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

func TestAPluginGetsTheFilesAndFoldersOfItsObjectAsTheyWereApplied(t *testing.T) {
	e, a := fileEnv(t, map[string]string{
		"page.txt":            "hello",
		"site/index.html":     "<h1>home</h1>",
		"site/css/a.css":      "body{}",
		"site/.up1xignore":    "*.bak\n",
		"site/old.bak":        "old",
		"site/run.sh":         "#!/bin/sh\n",
		"elsewhere/other.txt": "not in the snapshot",
	})
	m := e.mustApplyMachine(a, "m1", `{"page": "page.txt", "site": "site"}`)
	page, _ := m.Effective["page"].(map[string]any)
	site, _ := m.Effective["site"].(map[string]any)
	if page["path"] != "page.txt" || page["digest"] != "sha256:"+hexSum("hello") || fmt.Sprint(page["size"]) != "5" {
		t.Errorf("page = %v", page)
	}
	if site["path"] != "site" || fmt.Sprint(site["files"]) != "4" {
		t.Errorf("site = %v", site)
	}
	// What the workspace holds after the apply is not what the Run works on.
	e.files(map[string]string{"page.txt": "changed", "site/index.html": "changed"})
	e.start()
	name := e.submit(m, "read", runOptions{inputs: map[string]any{"do": "files"}})
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	want := map[string]any{
		"page": map[string]any{"blob": hexSum("hello")},
		"site": map[string]any{
			"blob": strings.TrimPrefix(site["digest"].(string), "sha256:"),
			"copy": map[string]any{
				"index.html":  hexSum("<h1>home</h1>"),
				"css/a.css":   hexSum("body{}"),
				".up1xignore": hexSum("*.bak\n"),
				"run.sh":      hexSum("#!/bin/sh\n"),
			},
			"writable": false,
		},
	}
	if diff := cmp.Diff(want, c.Status.Outputs); diff != "" {
		t.Errorf("outputs (-want +got):\n%s", diff)
	}
	e.noCopiesLeft()
}

func TestApplyRefusesAPathOutOfTheWorkspace(t *testing.T) {
	e, a := fileEnv(t, map[string]string{"page.txt": "p"})
	outside := filepath.Join(t.TempDir(), "luar")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(e.storeDir, "link")); err != nil {
		t.Fatal(err)
	}
	for spec, want := range map[string]string{
		`{"page": "../luar"}`: "/spec/page: '../luar' is not valid up1x-file: the path leads out of the workspace",
		`{"page": "link"}`:    "/spec/page: link leads out of the workspace through a symbolic link",
		`{"site": "link"}`:    "/spec/site: link leads out of the workspace through a symbolic link",
	} {
		_, err := e.applyMachine(a, "m1", spec, false)
		ae, ok := errors.AsType[*apply.Error](err)
		if !ok || ae.Reason != apply.ReasonInvalidSpec || !strings.Contains(ae.Message, want) {
			t.Errorf("apply %s = %v, want InvalidSpec with %q", spec, err, want)
		}
	}
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Get(t.Context(), object.Key{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: "m1"})
		return err
	})
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a refused Machine: %v, want it not stored", err)
	}
}

func TestApplyRefusesAFileAboveItsBound(t *testing.T) {
	e, a := fileEnv(t, nil)
	f, err := os.Create(filepath.Join(e.storeDir, "big"))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(f.Truncate(65<<20), f.Close()); err != nil {
		t.Fatal(err)
	}
	_, err = e.applyMachine(a, "m1", `{"page": "big"}`, false)
	if ae, ok := errors.AsType[*apply.Error](err); !ok || !strings.Contains(ae.Message, "a file may hold at most 67108864 (64 MiB)") {
		t.Errorf("apply = %v, want the bound of a file", err)
	}
}

func TestChangingOneByteConvergesAndChangingAnIgnoredFileDoesNot(t *testing.T) {
	e, a := fileEnv(t, map[string]string{"page.txt": "a", "site/i.html": "i", "site/.gitignore": "*.log\n", "site/x.log": "1"})
	spec := `{"page": "page.txt", "site": "site"}`
	key := object.Key{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: "m1"}
	// Nothing runs the converges, so each apply names the last one again.
	last := ""
	applied := func(what string) (int64, int) {
		t.Helper()
		res, err := e.applyMachine(a, "m1", spec, true)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		runs := slices.DeleteFunc(res.Runs, func(name string) bool { return name == last })
		if len(runs) > 0 {
			last = runs[0]
		}
		return e.objectRecord(key).Object.Metadata.Generation, len(runs)
	}
	if g, runs := applied("first apply"); g != 1 || runs != 1 {
		t.Fatalf("first apply: generation %d, %d Runs", g, runs)
	}
	e.files(map[string]string{"site/x.log": "2"})
	if g, runs := applied("an ignored file changed"); g != 1 || runs != 0 {
		t.Errorf("an ignored file changed: generation %d, %d Runs", g, runs)
	}
	e.files(map[string]string{"site/i.html": "j"})
	if g, runs := applied("a file of the folder changed"); g != 2 || runs != 1 {
		t.Errorf("a file of the folder changed: generation %d, %d Runs", g, runs)
	}
	e.files(map[string]string{"page.txt": "b"})
	if g, runs := applied("the file changed"); g != 3 || runs != 1 {
		t.Errorf("the file changed: generation %d, %d Runs", g, runs)
	}
}

func TestAFileThatChangesBetweenApprovalAndInvokeMakesTheRunStale(t *testing.T) {
	e, a := fileEnv(t, map[string]string{"page.txt": "a"})
	e.start()
	m := e.mustApplyMachine(a, "m1", `{"page": "page.txt"}`)
	name := e.submit(m, "risky", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	e.files(map[string]string{"page.txt": "b"})
	e.mustApplyMachine(a, "m1", `{"page": "page.txt"}`)
	if err := e.executor.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := e.get(name); c.Status.Phase != kinds.PhaseStale {
		t.Fatalf("phase = %s, want Stale", c.Status.Phase)
	}
}

func TestBlobGetGivesOnlyTheFilesOfTheTargetAndWhatItRefersTo(t *testing.T) {
	e, a := fileEnv(t, map[string]string{"mine.txt": "mine", "ref.txt": "ref", "theirs.txt": "theirs"})
	e.start()
	ref := e.mustApplyMachine(a, "ref", `{"page": "ref.txt"}`)
	theirs := e.mustApplyMachine(a, "theirs", `{"page": "theirs.txt"}`)
	m := e.mustApplyMachine(a, "m1", `{"page": "mine.txt", "other": "machine/ref"}`)
	for what, tc := range map[string]struct {
		rec  store.Record
		code int
	}{
		"the file of an object it refers to": {ref, 0},
		"the file of another object":         {theirs, int(jsonrpc.CodeDenied)},
	} {
		digest := tc.rec.Effective["page"].(map[string]any)["digest"]
		name := e.submit(m, "read", runOptions{inputs: map[string]any{"do": "files", "digest": digest}})
		c := e.awaitPhase(name, kinds.PhaseSucceeded)
		if fmt.Sprint(c.Status.Outputs["read"]) != fmt.Sprint(tc.code) {
			t.Errorf("blob/get of %s = %v, want %d", what, c.Status.Outputs["read"], tc.code)
		}
	}
}

// pluginTmp is the TMPDIR of the plugin machines.
func (e *execEnv) pluginTmp() string {
	return filepath.Join(e.stateDir, "machines", "tmp")
}

// noCopiesLeft waits until the TMPDIR of the plugin holds no copy of a
// folder: the copies go once the invoke ends, just after the Run does.
func (e *execEnv) noCopiesLeft() {
	e.t.Helper()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		matches, _ := filepath.Glob(filepath.Join(e.pluginTmp(), "up1x-dir-*"))
		if len(matches) == 0 {
			return
		}
		if time.Since(start) > 5*time.Second {
			e.t.Fatalf("copies left behind: %v", matches)
		}
	}
}

func TestTheCopiesOfADryRunAndOfAPlanGoOnceTheyEnd(t *testing.T) {
	e, a := fileEnv(t, map[string]string{"site/a": "a"})
	e.start()
	m := e.mustApplyMachine(a, "m1", `{"site": "site"}`)
	name := e.submit(m, "run", runOptions{dryRun: true, inputs: map[string]any{"do": "succeed"}})
	e.awaitPhase(name, kinds.PhaseSucceeded)
	e.noCopiesLeft()
	// The plan that an approval is about takes them too.
	name = e.submit(m, "diffed", runOptions{inputs: map[string]any{"do": "succeed"}})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	e.noCopiesLeft()
}

func TestApplyRefusesAPathThatATemplateGives(t *testing.T) {
	e, a := fileEnv(t, map[string]string{"shop.txt": "p"})
	_, err := e.applyMachine(a, "m1", `{"page": "${project.name}.txt"}`, false)
	if ae, ok := errors.AsType[*apply.Error](err); !ok || !strings.Contains(ae.Message, "/spec/page: the path of a file or folder is read when the spec is applied") {
		t.Errorf("apply = %v, want the path refused", err)
	}
}

func TestARunWhoseFoldersCannotBeCopiedFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a folder of mode 0500")
	}
	e, a := fileEnv(t, map[string]string{"site/a": "a"})
	e.start()
	m := e.mustApplyMachine(a, "m1", `{"site": "site"}`)
	// The instance runs, and its TMPDIR takes no copy.
	if _, err := e.plugins.Get(t.Context(), "machines"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.pluginTmp(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.pluginTmp(), 0o700) })
	name := e.submit(m, "read", runOptions{inputs: map[string]any{"do": "succeed"}})
	wantPhase(t, e.awaitPhase(name, kinds.PhaseFailed), kinds.PhaseFailed, run.ReasonDirsNotCopied)
}

func TestApplyRefusesAPathInsideAnObjectThatATemplateGives(t *testing.T) {
	f := machineFiles()
	def := "pkgs/machines/defs/machine.yaml"
	f[def] = strings.Replace(f[def], "properties: { size: { type: integer } }",
		"properties: { config: { type: object, properties: { file: { type: string, format: up1x-file } } } }", 1)
	e := newExecEnvWith(t, execSetup{files: f, kinds: []string{"Machine"}, actions: execActionNames, storeClock: true})
	e.files(map[string]string{"shop.txt": "p"})
	a := &apply.Applier{Store: e.store, Catalog: e.ws.Catalog, Project: render.Project{Name: "shop"}, Policies: e.set}
	_, err := e.applyMachine(a, "m1", `{"config": "${{'file': project.name + '.txt'}}"}`, false)
	if ae, ok := errors.AsType[*apply.Error](err); !ok || !strings.Contains(ae.Message, "/spec/config/file: the path of a file or folder is read when the spec is applied") {
		t.Errorf("apply = %v, want the path refused", err)
	}
}

func TestBlobGetGivesNoFileOfTheChildrenOfACompositionThatTheTargetRefersTo(t *testing.T) {
	f := machineFiles()
	def := "pkgs/machines/defs/machine.yaml"
	f[def] = strings.Replace(f[def], "properties: { size: { type: integer } }",
		"properties: { page: { type: string, format: up1x-file }, rack: { type: string, x-up1x-ref: { kind: machines.example.com/Rack } } }", 1)
	f["pkgs/machines/defs/rack.yaml"] = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: racks.machines.example.com }
spec:
  group: machines.example.com
  names: { kind: Rack, plural: racks, singular: rack }
  owner: { compose: true }
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        spec: { type: object, properties: { page: { type: string }, label: { type: string, format: up1x-file } } }
  compose:
    - id: one
      template: { apiVersion: machines.example.com/v1, kind: Machine, spec: { page: "${self.spec.page}" } }
`
	e := newExecEnvWith(t, execSetup{files: f, kinds: []string{"Machine"}, actions: execActionNames, storeClock: true})
	e.files(map[string]string{"child.txt": "child", "label.txt": "label", "mine.txt": "mine"})
	a := &apply.Applier{Store: e.store, Catalog: e.ws.Catalog, Project: render.Project{Name: "shop"}, Policies: e.set}
	rack := kerneltest.Object(t, e.ws.Catalog, "machines.example.com/Rack", "r1", `{"page": "child.txt", "label": "label.txt"}`)
	rack.Metadata.UID = ""
	if _, err := a.Apply(t.Context(), apply.Request{Objects: []object.Object{rack}, FieldManager: "cli", Principal: principal.User("budi"), Surface: principal.CLI, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	m := e.mustApplyMachine(a, "m1", `{"page": "mine.txt", "rack": "rack/r1"}`)
	e.start()
	for content, want := range map[string]int{"mine": 0, "label": 0, "child": int(jsonrpc.CodeDenied)} {
		name := e.submit(m, "read", runOptions{inputs: map[string]any{"do": "files", "digest": "sha256:" + hexSum(content)}})
		c := e.awaitPhase(name, kinds.PhaseSucceeded)
		if fmt.Sprint(c.Status.Outputs["read"]) != fmt.Sprint(want) {
			t.Errorf("blob/get of the file %s = %v, want %d", content, c.Status.Outputs["read"], want)
		}
	}
}
