package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/storeloc"
)

// removes answers up1x workspace remove at a terminal with answer.
func (w *ws) removes(answer string, args ...string) result {
	w.t.Helper()
	return w.up1x(opts{terminal: true, stdin: answer + "\n"}, append([]string{"workspace", "remove"}, args...)...)
}

// emptied deletes every object of w that runs an action when it goes.
func (w *ws) emptied() {
	w.t.Helper()
	if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "delete", "--all"); r.code != 0 {
		w.t.Fatalf("delete --all = %+v", r)
	}
}

// here returns the store folder of w, and a check that it holds what it does now, with the
// kernel that uses it, and that the workspace still points at it.
func (w *ws) here() (dir string, untouched func(when string)) {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	trust := w.trusts()
	return loc.Dir, func(when string) {
		w.t.Helper()
		now, err := w.location()
		if err != nil || *now != *loc {
			w.t.Errorf("%s: the workspace points at %v %v, want %v", when, now, err, loc)
		}
		if got := w.trusts(); got != trust || got == "" {
			w.t.Errorf("%s: trust.yaml = %q, want %q", when, got, trust)
		}
		if r := w.up1x(opts{}, "get", "machine/m1"); r.code != 0 {
			w.t.Errorf("%s: the store lost its objects: %+v", when, r)
		}
	}
}

// trusts returns the entry of w in trust.yaml, or nothing.
func (w *ws) trusts() string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.home(), ".up1x", "trust.yaml"))
	if err != nil {
		w.t.Fatal(err)
	}
	for e := range strings.SplitSeq(string(data), "- path: ") {
		if strings.HasPrefix(e, w.dir+"\n") {
			return strings.TrimSpace(e)
		}
	}
	return ""
}

func missing(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s is left: %v", p, err)
		}
	}
}

func TestRemovingAWorkspaceLeavesTheOthersAndTheFilesOfTheUser(t *testing.T) {
	t.Parallel()
	w := applied(t)
	other := w.copyTo("other")
	other.must("store", "fork")
	other.must("trust")
	other.must("apply")
	_, untouched := other.here()
	_, info, _ := other.kernelInfo()

	// What up1x made is still there, so nothing goes.
	store, same := w.here()
	r := w.removes("y")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "Machine/m1") || !strings.Contains(r.stderr, "up1x delete --all") {
		t.Errorf("workspace remove with an object = %+v, want it refused with its name", r)
	}
	same("after the refusal")

	w.emptied()
	entry, err := os.ReadFile(filepath.Join(w.dir, "up1x.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	r = w.removes("y")
	if r.code != 0 || !strings.Contains(r.stdout, "Project shop") || !strings.Contains(r.stdout, store) || !strings.Contains(r.stdout, w.dir+" stay") {
		t.Fatalf("workspace remove = %+v", r)
	}
	missing(t, store, filepath.Join(w.dir, storeloc.MetaFolder))
	if got := w.trusts(); got != "" {
		t.Errorf("trust.yaml = %q, want no entry of %s", got, w.dir)
	}
	if now, err := os.ReadFile(filepath.Join(w.dir, "up1x.yaml")); err != nil || string(now) != string(entry) {
		t.Errorf("up1x.yaml = %q %v", now, err)
	}
	if _, now, there := other.kernelInfo(); !there || now.PID != info.PID {
		t.Errorf("the kernel of the other workspace was %d and is %+v", info.PID, now)
	}
	untouched("after the removal of another workspace")

	if r := w.removes("y"); r.code != 0 || !strings.Contains(r.stdout, "keeps nothing") {
		t.Errorf("a second workspace remove = %+v", r)
	}
	missing(t, filepath.Join(w.dir, storeloc.MetaFolder))

	// The next apply starts anew.
	w.must("trust")
	w.must("apply")
	if now, _ := w.here(); now == store {
		t.Error("the store is the one that was removed")
	}
	if runs := strings.TrimSpace(w.must("get", "runs").stdout); strings.Count(runs, "\n") != 1 {
		t.Errorf("get runs = %q, want the converge of the new store alone", runs)
	}
}

func TestAWorkspaceStaysWithoutAYes(t *testing.T) {
	t.Parallel()
	w := applied(t)
	_, untouched := w.here()
	for _, answer := range []string{"n", ""} {
		if r := w.removes(answer, "--force"); r.code != cli.ExitFailed || !strings.Contains(r.stdout, "[y/N]") {
			t.Errorf("the answer %q = %+v, want 1", answer, r)
		}
		untouched("after a no")
	}
	r := w.up1x(opts{stdin: "y\n"}, "workspace", "remove", "--force")
	if r.code != cli.ExitUsage || !strings.Contains(r.stdout, w.dir) || !strings.Contains(r.stdout, "1 Runs") || strings.Contains(r.stdout, "[y/N]") {
		t.Errorf("without a terminal = %+v, want what would go, and 2", r)
	}
	untouched("without a terminal")
	r = w.up1x(opts{terminal: true, stdin: "y\n", env: []string{"UP1X_AGENT=1"}}, "workspace", "remove", "--force")
	if r.code != cli.ExitDenied || !strings.Contains(r.stderr, "agent") {
		t.Errorf("for an agent = %+v, want 3", r)
	}
	untouched("for an agent")
}

func TestAWorkspaceWhoseFolderIsGoneIsRemovedByItsPath(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.summary(loaded)
	store, _ := w.here()
	_, info, _ := w.kernelInfo()
	w.killLeft(info.PID)
	// Its Package goes with it.
	if err := os.RemoveAll(w.dir); err != nil {
		t.Fatal(err)
	}
	if r := w.removes("y"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "Machine/m1") {
		t.Errorf("workspace remove = %+v, want it refused with the object of the Package that is gone", r)
	}
	if _, err := os.Stat(filepath.Join(store, storeloc.DatabaseFile)); err != nil {
		t.Fatal(err)
	}
	r := w.removes("y", "--force")
	if r.code != 0 || !strings.Contains(r.stdout, "Machine/m1") || !strings.Contains(r.stdout, "if you moved the workspace") || strings.Contains(r.stdout, "your own files") {
		t.Errorf("workspace remove --force = %+v", r)
	}
	missing(t, store, w.dir)
	if !ended(info.PID) {
		t.Error("the kernel still runs")
	}
	if r := w.removes("y"); r.code != cli.ExitUsage {
		t.Errorf("a second workspace remove = %+v, want 2", r)
	}
}

func TestACopyOfAWorkspaceDoesNotRemoveTheStoreOfTheOriginal(t *testing.T) {
	t.Parallel()
	w := applied(t)
	_, untouched := w.here()
	c := w.copyTo("shop-copy")
	for _, kernel := range []string{"runs", "stopped"} {
		if kernel == "stopped" {
			w.must("kernel", "stop")
		}
		if r := c.removes("y", "--force"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "up1x store fork") {
			t.Errorf("workspace remove in a copy, whose kernel %s = %+v, want it refused", kernel, r)
		}
		untouched("after the copy was refused")
	}
}

func TestPointersToTheStoreOfAnotherWorkspaceRemoveNothing(t *testing.T) {
	t.Parallel()
	w := applied(t)
	store, untouched := w.here()
	thief := w.at("thief")
	thief.write("up1x.yaml", "up1x: 1\nproject: { name: thief }\n", 0o600)
	thief.must("apply")
	thief.must("kernel", "stop")
	own, err := thief.location()
	if err != nil {
		t.Fatal(err)
	}
	thief.write(filepath.Join(storeloc.MetaFolder, storeloc.StorePathFile), store+"\n", 0o600)
	if r := thief.removes("y", "--force"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "not a store folder of this workspace") {
		t.Errorf("with the path of another store = %+v, want it refused", r)
	}
	untouched("after a wrong path")
	// With its id too, it is a copy.
	thief.write(filepath.Join(storeloc.MetaFolder, storeloc.IDFile), w.id()+"\n", 0o600)
	w.must("kernel", "stop")
	if r := thief.removes("y", "--force"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, w.dir) {
		t.Errorf("with the id of another store = %+v, want it refused", r)
	}
	untouched("after a wrong id")
	if _, err := os.Stat(own.Database()); err != nil {
		t.Errorf("the store of the workspace itself is gone: %v", err)
	}
}

func TestAWorkspaceOfAProjectKeepsItsFileInTheUp1xFolder(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	away := w.at("away")
	away.must("init", "-p", "lamps")
	dir := filepath.Join(w.home(), ".up1x", "projects", "lamps")
	lamps := w.at(filepath.Join(".up1x", "projects", "lamps"))
	t.Cleanup(lamps.stopKernel)
	lamps.write("up1x.yaml", "up1x: 1\nproject: { name: lamps }\n", 0o600)
	away.must("apply", "-p", "lamps")
	store, _ := lamps.location()
	r := away.removes("y", "-p", "lamps", "--force")
	if r.code != 0 || !strings.Contains(r.stdout, dir+" stay") {
		t.Errorf("workspace remove -p lamps = %+v, want where its files stay", r)
	}
	missing(t, store.Dir, filepath.Join(dir, storeloc.MetaFolder))
	if _, err := os.Stat(filepath.Join(dir, "up1x.yaml")); err != nil {
		t.Error(err)
	}
}

func TestAStoreFolderThatIsMissingNeedsForce(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.must("kernel", "stop")
	store, _ := w.here()
	if err := os.RemoveAll(store); err != nil {
		t.Fatal(err)
	}
	if r := w.removes("y"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "--force") {
		t.Errorf("workspace remove = %+v, want it refused", r)
	}
	if r := w.removes("y", "--force"); r.code != 0 {
		t.Errorf("workspace remove --force = %+v", r)
	}
	missing(t, store, filepath.Join(w.dir, storeloc.MetaFolder))
}

func TestTheValuesOfSecretsAreNamedBeforeTheyGo(t *testing.T) {
	t.Parallel()
	w := secrets(t)
	if r := w.up1x(opts{stdin: "a-long-value"}, "secret", "set", "plain"); r.code != 0 {
		t.Fatalf("secret set = %+v", r)
	}
	if r := w.removes("n", "--force"); !strings.Contains(r.stdout, "up1x store backup") || !strings.Contains(r.stdout, "in the keyring") || strings.Contains(r.stdout, " 0 Secrets") {
		t.Errorf("workspace remove = %+v, want the Secrets counted and the backup", r)
	}
}

func TestTheFilesThatActionsKeepGoOnlyWithForce(t *testing.T) {
	t.Parallel()
	w := applied(t)
	store, _ := w.here()
	state := filepath.Join(store, "objects", "stacks.example.com", "net", "state.json")
	if err := os.MkdirAll(filepath.Join(filepath.Dir(state), "..", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte(strings.Repeat("a", 1600)), 0o600); err != nil {
		t.Fatal(err)
	}
	// It holds them back also when nothing else does.
	w.emptied()
	folder := filepath.Dir(state) + " (1.6 KiB)"
	if r := w.removes("y"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, folder) || !strings.Contains(r.stderr, "--force") || strings.Contains(r.stderr, "empty") {
		t.Errorf("workspace remove = %+v, want it refused with the folder", r)
	}
	if _, err := os.Stat(state); err != nil {
		t.Error(err)
	}
	// A backup does not have them, and says so.
	if r := w.up1x(opts{}, "store", "backup", filepath.Join(t.TempDir(), "backup")); r.code != 0 || !strings.Contains(r.stderr, "the backup does not have") || !strings.Contains(r.stderr, folder) {
		t.Errorf("store backup = %+v, want a warning that names the folder", r)
	}
	r := w.removes("n", "--force")
	if r.code != cli.ExitFailed || !strings.Contains(r.stdout, "go too: "+folder) {
		t.Errorf("workspace remove --force = %+v, want it to show the folder and to ask", r)
	}
	if _, err := os.Stat(state); err != nil {
		t.Error(err)
	}
	if r := w.removes("y", "--force"); r.code != 0 {
		t.Errorf("workspace remove --force = %+v", r)
	}
	missing(t, store)
}

func TestAWorkspaceOfAServerIsNotRemovedHere(t *testing.T) {
	t.Parallel()
	w := applied(t)
	_, untouched := w.here()
	w.config("contexts: { team: { url: \"http://127.0.0.1:1\" } }\nworkspaces: { " + w.dir + ": team }\n")
	if r := w.removes("y", "--force"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "context team") {
		t.Errorf("workspace remove = %+v, want it refused", r)
	}
	w.config("{}\n")
	untouched("after the refusal")
}
