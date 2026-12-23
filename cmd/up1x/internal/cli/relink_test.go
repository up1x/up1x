package cli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
)

// id returns the id of the workspace w.
func (w *ws) id() string {
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.dir, storeloc.MetaFolder, storeloc.IDFile))
	if err != nil {
		w.t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

// summary waits until the kernel of w has written a summary for which ok
// holds, and returns it.
func (w *ws) summary(ok func(storeloc.Summary) bool) storeloc.Summary {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	var last storeloc.Summary
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		sum, found, err := storeloc.ReadSummary(loc.Dir)
		if err != nil {
			w.t.Fatal(err)
		}
		if found && ok(sum) {
			return sum
		}
		last = sum
	}
	w.t.Fatalf("summary of %s = %+v, never as wanted", w.dir, last)
	return last
}

// copyTo copies w, as cp -r does, to the folder name beside it.
func (w *ws) copyTo(name string) *ws {
	w.t.Helper()
	dst := filepath.Join(filepath.Dir(w.dir), name)
	if out, err := exec.CommandContext(w.t.Context(), "cp", "-R", w.dir, dst).CombinedOutput(); err != nil {
		w.t.Fatalf("cp: %v %s", err, out)
	}
	c := &ws{t: w.t, dir: dst, env: w.env}
	w.t.Cleanup(c.stopKernel)
	return c
}

// relink relinks w to the store id once the kernel that stopped last has
// let go of its lock, a moment after it is gone from view.
func (w *ws) relink(id string) {
	w.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		r := w.up1x(opts{}, "store", "relink", id)
		if r.code == 0 {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("relink = %d %q", r.code, r.stderr)
		}
	}
}

func anySummary(storeloc.Summary) bool { return true }

func TestAStoreThatGitCleanLeftIsListedByDoctorAndRelinkedBack(t *testing.T) {
	t.Parallel()
	w := applied(t)
	id := w.id()
	w.summary(anySummary)
	w.forget()

	r := w.up1x(opts{}, "doctor")
	if !strings.Contains(r.stdout, "up1x store relink "+id) || !strings.Contains(r.stdout, w.dir) {
		t.Fatalf("doctor = %q, want the store left behind with its last path and the relink", r.stdout)
	}
	w.relink(id)
	if w.id() != id {
		t.Errorf("id after relink = %s, want %s", w.id(), id)
	}
	if r := w.must("get", "machine/m1"); !strings.Contains(r.stdout, "m1") {
		t.Errorf("get after relink = %q, want the object of the store", r.stdout)
	}
	if r := w.up1x(opts{}, "doctor"); strings.Contains(r.stdout, "up1x store relink") {
		t.Errorf("doctor after relink = %q, want no store left behind", r.stdout)
	}
}

func TestACopiedWorkspaceForksAStoreOfItsOwnAndTheOriginalKeepsItsStore(t *testing.T) {
	t.Parallel()
	w := applied(t)
	id := w.id()
	scope := w.summary(anySummary).Scope
	w.stopKernel()
	c := w.copyTo("shop-copy")

	if r := c.up1x(opts{}, "get", "machine/m1"); r.code == 0 {
		t.Fatalf("get in the copy = %d %q, want the kernel to refuse a copy", r.code, r.stderr)
	}
	loc, err := c.location()
	if err != nil {
		t.Fatal(err)
	}
	if log, _ := os.ReadFile(filepath.Join(loc.Dir, "kernel.log")); !strings.Contains(string(log), "up1x store fork") {
		t.Fatalf("kernel log = %q, want the copy refused with up1x store fork", log)
	}
	r := c.must("store", "fork")
	if !strings.Contains(r.stdout, "up1x adopt --from-scope "+scope) {
		t.Errorf("fork = %q, want the adopt of scope %s", r.stdout, scope)
	}
	if c.id() == id {
		t.Fatalf("the copy kept the id %s", id)
	}
	c.must("trust")
	c.must("apply")
	if got := c.summary(anySummary).Scope; got == scope {
		t.Errorf("the forked store has the fencing scope %s of the original", got)
	}

	if r := w.must("get", "machine/m1"); !strings.Contains(r.stdout, "m1") || w.id() != id {
		t.Errorf("original after fork = %q id %s, want its store", r.stdout, w.id())
	}
	if got := w.summary(anySummary).Scope; got != scope {
		t.Errorf("original scope = %s, want %s", got, scope)
	}
	list := w.must("workspace", "list").stdout
	if !strings.Contains(list, w.dir+" ") || !strings.Contains(list, c.dir+" ") || strings.Count(list, "shop ") < 2 {
		t.Errorf("workspace list = %q, want both workspaces of Project shop", list)
	}
}

func TestRelinkingAStoreThatAKernelUsesIsRefused(t *testing.T) {
	t.Parallel()
	w := applied(t)
	id := w.id()
	w.summary(anySummary)
	c := w.copyTo("shop-copy")

	r := c.up1x(opts{}, "store", "relink", id)
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "a kernel holds") {
		t.Fatalf("relink = %d %q, want it refused", r.code, r.stderr)
	}
	if got := w.summary(anySummary).Workspace; got != w.dir {
		t.Errorf("the store records %s, want %s", got, w.dir)
	}
}

func TestTheSummaryFollowsARunAndWorkspaceListNeitherStartsAKernelNorReadsAStore(t *testing.T) {
	t.Parallel()
	w := applied(t)
	r := w.up1x(opts{}, "run", "machine/m1", "risky")
	if r.code != cli.ExitAwaiting {
		t.Fatalf("run risky = %d %q %q, want 4", r.code, r.stdout, r.stderr)
	}
	name := strings.TrimSpace(r.stdout[strings.LastIndex(r.stdout, "up1x approve ")+len("up1x approve "):])
	before := w.summary(func(s storeloc.Summary) bool { return s.ActiveRuns == 1 && s.PendingInputs == 1 })
	w.must("approve", name, "--reject")
	after := w.summary(func(s storeloc.Summary) bool { return s.ActiveRuns == 0 && s.PendingInputs == 0 })
	if !after.LastActive.After(before.LastActive) || after.Project != "shop" {
		t.Errorf("summary after the Run = %+v, before %+v", after, before)
	}

	w.stopKernel()
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	// A database that cannot be read shows that the list never opens one.
	if err := os.WriteFile(loc.Database(), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := w.must("workspace", "list").stdout
	if !strings.Contains(list, w.dir) || !strings.Contains(list, "shop") {
		t.Errorf("workspace list = %q, want the workspace", list)
	}
	if _, running, _ := daemon.ReadInfo(loc.Dir); running {
		t.Error("workspace list started a kernel")
	}
}

func TestRelinkAfterAStoreWasMadeInTheMeantimeLeavesThatStoreUnlisted(t *testing.T) {
	t.Parallel()
	w := applied(t)
	id := w.id()
	w.summary(anySummary)
	w.forget()
	// A command after git clean makes a store of its own, and its kernel
	// writes a summary of this workspace.
	_ = w.up1x(opts{}, "get", "machine/m1")
	temp := w.id()
	w.summary(anySummary)

	if r := w.up1x(opts{}, "store", "relink", id); r.code != cli.ExitUsage {
		t.Fatalf("relink while the kernel of the store made meanwhile runs = %d %q, want it refused", r.code, r.stderr)
	}
	w.stopKernel()
	w.relink(id)
	if r := w.up1x(opts{}, "doctor"); strings.Contains(r.stdout, temp) {
		t.Errorf("doctor = %q, want no word of the store %s", r.stdout, temp)
	}
	if list := w.must("workspace", "list").stdout; strings.Count(list, w.dir+" ") != 1 {
		t.Errorf("workspace list = %q, want the workspace once", list)
	}
}

func TestAForkIsRefusedWhileTheKernelOfTheWorkspaceRuns(t *testing.T) {
	t.Parallel()
	w := applied(t)
	id := w.id()
	w.summary(anySummary)
	if r := w.up1x(opts{}, "store", "fork"); r.code != cli.ExitUsage || w.id() != id {
		t.Errorf("fork = %d %q, id %s, want it refused and the id %s kept", r.code, r.stderr, w.id(), id)
	}
	for _, flag := range []string{"--with-key", "--fork"} {
		if r := w.up1x(opts{}, "store", "fork", flag); r.code != cli.ExitUsage {
			t.Errorf("fork %s = %d, want a usage error", flag, r.code)
		}
	}
}

func TestAnAgentCannotRelinkOrForkTheStore(t *testing.T) {
	t.Parallel()
	w := applied(t)
	id := w.id()
	for _, args := range [][]string{{"store", "fork"}, {"store", "relink", id}} {
		r := w.up1x(opts{env: []string{"UP1X_AGENT=1"}}, args...)
		if r.code != cli.ExitDenied || !strings.Contains(r.stderr, "an agent cannot") {
			t.Errorf("%v by an agent = %d %q, want 3", args, r.code, r.stderr)
		}
	}
	if w.id() != id {
		t.Errorf("id = %s, want %s", w.id(), id)
	}
}

func TestDoctorOnlyNotesTheStoreOfAWorkspaceRemovedElsewhere(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.summary(anySummary)
	w.stopKernel()
	c := w.copyTo("shop-copy")
	c.must("store", "fork")
	c.must("trust")
	c.must("apply")
	c.summary(anySummary)
	c.stopKernel()
	gone := c.id()
	if err := os.RemoveAll(c.dir); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(opts{}, "doctor")
	if !strings.Contains(r.stdout, "note: the store") || !strings.Contains(r.stdout, gone) || strings.Contains(r.stdout, "warning: the store") {
		t.Errorf("doctor = %q, want a note of the store %s, not a warning", r.stdout, gone)
	}
}
