package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/storeloc"
)

// at returns w with its commands run in the folder dir of its home, which it makes.
func (w *ws) at(dir string) *ws {
	w.t.Helper()
	other := *w
	other.dir = filepath.Join(w.home(), dir)
	if err := os.MkdirAll(other.dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	return &other
}

func TestAWorkspaceIsChosenByTheNameOfItsProject(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	away := w.at("away")
	if r := away.up1x(opts{}, "get", "-p", "shop", "machines"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "up1x -p shop init") {
		t.Errorf("get -p of a workspace that no command used = %d %q, want 2", r.code, r.stderr)
	}
	w.must("trust")
	w.must("apply")
	// The summary of the store has the name within a second only.
	if r := away.must("get", "-p", "shop", "machines"); !strings.Contains(r.stdout, "m1") {
		t.Errorf("get -p shop right after the apply = %q, want m1", r.stdout)
	}
	if r := away.must("run", "machine/m1", "--project", "shop", "--dry-run"); !strings.Contains(r.stderr, "Machine/m1 run Succeeded") {
		t.Errorf("run --project shop = %q %q, want that of machine/m1", r.stdout, r.stderr)
	}
	if got := away.mcp("-p", "shop").ok("up1x_get", map[string]any{"up1x_target": "m/m1"}); at(got, "metadata", "name") != "m1" {
		t.Errorf("up1x mcp -p shop gives %v, want m1", got)
	}

	r := away.up1x(opts{}, "get", "-p", "shpo", "machines")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, `did you mean "shop"?`) || !strings.Contains(r.stderr, "up1x -p shpo init") {
		t.Errorf("get -p shpo = %d %q, want the name that was meant and init", r.code, r.stderr)
	}
	if r := away.up1x(opts{}, "init", "-p", "shop"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, w.dir) {
		t.Errorf("init -p shop = %d %q, want a refusal that names %s", r.code, r.stderr, w.dir)
	}

	// A clone that calls its Project the same is never chosen, nor is this one.
	clone := w.at("clone")
	clone.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n", 0o600)
	defer clone.stopKernel()
	_ = clone.up1x(opts{}, "get", "projects")
	clone.summary(anySummary)
	before := w.must("get", "runs", "-o", "json").stdout
	r = away.up1x(opts{}, "run", "-p", "shop", "machine/m1")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, w.dir+"\n") || !strings.Contains(r.stderr, clone.dir+"\n") || !strings.Contains(r.stderr, "-C") {
		t.Errorf("run -p shop with a clone = %d %q, want both folders", r.code, r.stderr)
	}
	if after := w.must("get", "runs", "-o", "json").stdout; after != before {
		t.Errorf("get runs = %q, want no new Run", after)
	}
	// One that is gone does not count.
	clone.stopKernel()
	if err := os.Rename(clone.dir, clone.dir+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(clone.dir+"-old", ".up1x")); err != nil {
		t.Fatal(err)
	}
	away.must("get", "-p", "shop", "machines")
}

func TestInitMakesAProjectWithoutAFolderOfItsOwn(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	projects := filepath.Join(w.home(), ".up1x", "projects")
	if r := w.up1x(opts{}, "init", "-p", "../x"); r.code != cli.ExitUsage || slices.Contains(names(t, w.home()), ".up1x") {
		t.Errorf("init -p ../x = %d %q and left %q, want 2 and nothing made", r.code, r.stderr, names(t, w.home()))
	}
	for _, name := range []string{"../x", "Home", "a/b", ".."} {
		if r := w.up1x(opts{}, "init", "-p", name); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "lowercase letters") {
			t.Errorf("init -p %s = %d %q, want 2", name, r.code, r.stderr)
		}
		if r := w.up1x(opts{}, "status", "-p", name); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "lowercase letters") {
			t.Errorf("status -p %s = %d %q, want 2", name, r.code, r.stderr)
		}
	}
	if got := names(t, projects); len(got) > 0 {
		t.Fatalf("names that are none left %q", got)
	}
	r := w.must("init", "-p", "lamps")
	if !strings.HasSuffix(r.stdout, "in any folder, run next:\n  up1x -p lamps apply\n  up1x -p lamps run hello\n") || r.stderr != "" {
		t.Errorf("init -p lamps = %q %q, want the commands to run next", r.stdout, r.stderr)
	}
	file := filepath.Join(projects, "lamps", "up1x.yaml")
	data, err := os.ReadFile(file)
	if err != nil || !strings.Contains(string(data), "project: { name: lamps }") {
		t.Fatalf("%s = %q, %v; want the Project lamps", file, data, err)
	}
	if r := w.up1x(opts{}, "init", "-p", "lamps"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, filepath.Join(projects, "lamps")) {
		t.Errorf("the second init -p lamps = %d %q, want a refusal that names the folder", r.code, r.stderr)
	}

	// The flags that choose a workspace are given one at a time, and each counts
	// more than UP1X_FILE.
	for _, args := range [][]string{{"status", "-p", "lamps", "-g"}, {"status", "-p", "lamps", "-f", "up1x.yaml"}, {"status", "-g", "-f", "up1x.yaml"}, {"init", "-p", "x", "-g"}} {
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "give one of them") {
			t.Errorf("%v = %d %q, want 2", args, r.code, r.stderr)
		}
	}
	if r := w.up1x(opts{}, "status", "-p", "lamps", "--context", "team"); r.code != cli.ExitUsage {
		t.Errorf("status with -p and --context = %d %q, want 2", r.code, r.stderr)
	}
	w.must("init", "-g")
	env := []string{"UP1X_FILE=" + filepath.Join(w.dir, "up1x.yaml")}
	for _, tc := range []struct{ flags, want string }{{"-g", "global"}, {"-plamps", filepath.Join("projects", "lamps")}} {
		if r := w.up1x(opts{env: env}, "doctor", tc.flags); !strings.Contains(r.stdout, "workspace "+filepath.Join(w.home(), ".up1x", tc.want)+",") {
			t.Errorf("doctor %s with UP1X_FILE = %q %q, want the workspace %s", tc.flags, r.stdout, r.stderr, tc.want)
		}
	}
}

func TestAProjectInAFileOfAnotherNameIsNotTakenForTheOneBesideIt(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	entry := files()["up1x.yaml"]
	w.write("shop.yaml", entry, 0o600)
	w.write("up1x.yaml", strings.Replace(entry, "name: shop }", "name: demo }", 1), 0o600)
	w.must("trust", "-f", "shop.yaml")
	w.must("apply", "-f", "shop.yaml")
	w.summary(func(s storeloc.Summary) bool { return s.Project == "shop" })
	r := w.at("away").up1x(opts{}, "get", "-p", "shop", "machines")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "-f "+filepath.Join(w.dir, "shop.yaml")) {
		t.Errorf("get -p shop = %d %q %q, want 2 and the -f that chooses it", r.code, r.stdout, r.stderr)
	}
	// Applied from the usual file, it is found again.
	w.write("up1x.yaml", entry, 0o600)
	w.must("apply")
	w.summary(func(s storeloc.Summary) bool { return s.Entry == "up1x.yaml" })
	w.at("away").must("get", "-p", "shop", "machines")
}
