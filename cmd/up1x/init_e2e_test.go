package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The files of other tools that lie next to manifests of up1x.
const (
	composeFile = "services:\n  web: { image: nginx }\n"
	kubeFile    = "apiVersion: apps/v1\nkind: Deployment\nmetadata: { name: web }\nspec: { replicas: 1 }\n---\n" +
		"apiVersion: v1\nkind: Service\nmetadata: { name: web }\nspec: { ports: [{ port: 80 }] }\n"
)

// newFolder makes the folder name, which is in no workspace, the one that the commands of w
// run in, with files.
func (w *world) newFolder(name string, files map[string]string) {
	w.t.Helper()
	w.ws = filepath.Join(w.repo, name)
	if err := os.MkdirAll(w.ws, 0o700); err != nil {
		w.t.Fatal(err)
	}
	for file, content := range files {
		w.write(file, content)
	}
}

func TestInitIncludesTheManifestsThatAreThere(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// What another workspace got with -f is no part of the new one.
	w.write("up1x.yaml", "up1x: 1\nproject: { name: other }\n")
	w.must("apply")
	w.applies(nil, commandManifest("job"))
	w.stopKernel()

	w.newFolder("shop", map[string]string{
		"job.yaml": commandManifest("job"), "compose.yaml": composeFile, "kube.yml": kubeFile, "sub/deep.yaml": commandManifest("deep"),
	})
	r := w.must("init")
	if want := "up1x: 1\nproject: { name: shop }\ninclude:\n  - job.yaml\n"; w.entry() != want {
		t.Errorf("up1x.yaml is\n%s\nwant\n%s", w.entry(), want)
	}
	if !strings.Contains(r.stdout, "job.yaml") || !strings.HasSuffix(r.stdout, "\n  up1x apply\n") || strings.Contains(r.stdout, "compose") || r.stderr != "" {
		t.Errorf("init = %q %q, want what it included and the command to run next", r.stdout, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(w.ws, ".up1x")); err == nil {
		t.Error("init made .up1x")
	}
	w.must("apply")
	w.wantPrints("after init and apply", nil, "ran-job\n", "run", "job")
}

func TestInitNamesTheGroupsWhosePackagesAreMissing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const lamp = "---\napiVersion: lamps.example.com/v1\nkind: Lamp\nmetadata: { name: desk }\nspec: {}\n"
	w.newFolder("home", map[string]string{"all.yaml": commandManifest("job") + lamp, "lamp.yaml": strings.TrimPrefix(lamp, "---\n")})
	r := w.must("init")
	if !strings.HasSuffix(w.entry(), "\ninclude:\n  - all.yaml\n") {
		t.Errorf("up1x.yaml is\n%s\nwant all.yaml alone included", w.entry())
	}
	if !strings.Contains(r.stderr, "lamps.example.com") || !strings.Contains(r.stderr, "packages") || strings.Contains(r.stderr, "exec.up1x.dev") {
		t.Errorf("init says %q, want the group whose Package is missing", r.stderr)
	}
}

func TestInitWithGAndPIncludesWhatIsInTheirFolders(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for args, folder := range map[string]string{"-g": "global", "-p lamps": "projects/lamps"} {
		dir := filepath.Join(filepath.Dir(w.cfg), folder)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "job.yaml"), []byte(commandManifest("job")), 0o600); err != nil {
			t.Fatal(err)
		}
		r := w.must(append(strings.Fields(args), "init")...)
		data, err := os.ReadFile(filepath.Join(dir, "up1x.yaml"))
		if err != nil || !strings.HasSuffix(string(data), "\ninclude:\n  - job.yaml\n") || !strings.HasSuffix(r.stdout, "\n  up1x "+args+" apply\n") {
			t.Errorf("up1x %s init wrote %q (%v) and says %q, want job.yaml included", args, data, err, r.stdout)
		}
	}
}

func TestInitWithoutAManifestToIncludeWritesTheExample(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.newFolder("shop", nil)
	w.must("init")
	want := w.entry()
	if !strings.Contains(want, "\n  hello:\n") || strings.Contains(want, "include") {
		t.Fatalf("up1x.yaml of an empty folder is\n%s\nwant the example", want)
	}
	for name, content := range map[string]string{
		"compose.yaml": composeFile, "kube.yaml": kubeFile, "broken.yaml": commandManifest("job") + "---\nspec: [\n", "empty.yaml": "",
		"mixed.yaml": commandManifest("job") + "---\n" + composeFile, "kernel.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: p }\nspec: { decision: maybe }\n",
		"up1x.prod.yaml": overlayManifest("hello"), "up1x-package.yaml": "package: { name: lamps, version: 0.1.0 }\n", "job.txt": commandManifest("job"),
	} {
		w.newFolder(filepath.Join(strings.ReplaceAll(name, ".", "-"), "shop"), map[string]string{name: content})
		if r := w.must("init"); w.entry() != want || r.stderr != "" {
			t.Errorf("beside %s, init wrote\n%s\nand says %q, want the example without a word", name, w.entry(), r.stderr)
		}
	}
}

func TestInitBesideAnEntryFileWritesNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const root = "up1x: 1\nproject: { name: mine }\n"
	w.newFolder("shop", map[string]string{"up1x.yaml": root, "job.yaml": commandManifest("job")})
	if r := w.up1x(nil, "init"); r.code != 2 || !strings.Contains(r.stderr, "up1x.yaml is there already") || w.entry() != root {
		t.Errorf("init = %d %q, and up1x.yaml is\n%s\nwant it refused and the file as it was", r.code, r.stderr, w.entry())
	}
	if files, err := os.ReadDir(w.ws); err != nil || len(files) != 2 {
		t.Errorf("the folder holds %v (%v), want the two files that were there", files, err)
	}
}
