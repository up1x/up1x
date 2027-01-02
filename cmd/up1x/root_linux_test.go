package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
)

// The tests here run up1x as root, as in a container that has only root,
// so they run only in the container of make test-root.

// rootWorld is a world of root whose workspace and up1x program other
// users may reach, as plugins and actions with privilege user run as
// nobody.
func rootWorld(t *testing.T) *world {
	t.Helper()
	if os.Getuid() != 0 || os.Getenv("UP1X_TEST_ROOT") == "" {
		t.Skip("needs root in the container of make test-root")
	}
	w := newWorld(t)
	// The plugins of up1x are up1x itself, so others have to reach that.
	w.program = filepath.Join(t.TempDir(), "bin", "up1x")
	copyFile(t, built.up1x, w.program, 0o755)
	for _, from := range []string{w.ws, filepath.Dir(w.program)} {
		for d := from; d != filepath.Dir(d) && d != os.TempDir(); d = filepath.Dir(d) {
			if err := os.Chmod(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	return w
}

// allowRoot gives every command of w the leave to run the kernel as root.
func (w *world) allowRoot() { w.env = append(w.env, "UP1X_ALLOW_ROOT=1") }

// kernelRuns reports whether a kernel of the workspace wrote its discovery
// file.
func (w *world) kernelRuns() bool {
	w.t.Helper()
	for _, kv := range w.env {
		if k, v, _ := strings.Cut(kv, "="); k == "XDG_RUNTIME_DIR" || k == "HOME" || k == "UP1X_HOME" {
			w.t.Setenv(k, v)
		}
	}
	loc, err := storeloc.Find(w.ws)
	if err != nil {
		return false
	}
	_, ok, _ := daemon.ReadInfo(loc.Dir)
	return ok
}

// procStatus returns the lines of a /proc/<pid>/status that a log holds,
// by name, with their fields separated by single spaces.
func procStatus(log string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(log) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), ":")
		out[k] = strings.Join(strings.Fields(v), " ")
	}
	return out
}

func TestRootKernelNeedsLeaveFromTheUser(t *testing.T) {
	w := rootWorld(t)
	// What a workspace says never lets the kernel run as root.
	w.write(".env", "UP1X_ALLOW_ROOT=1\n")
	w.write(".up1x/config.yaml", "allowRoot: true\n")
	for _, extra := range [][]string{nil, {"UP1X_ALLOW_ROOT=true"}, {"UP1X_ALLOW_ROOT=yes"}} {
		for _, args := range [][]string{{"trust"}, {"kernel"}} {
			r := w.up1x(extra, args...)
			if r.code == 0 || !strings.Contains(r.stderr, "run up1x without sudo") {
				t.Errorf("up1x %v with %v = %d %q, want the kernel to refuse root", args, extra, r.code, r.stderr)
			}
		}
	}
	if w.kernelRuns() {
		t.Error("a kernel runs")
	}
	// The configuration of the user does.
	w.config("allowRoot: true\n")
	if r := w.must("apply"); !strings.Contains(r.stdout, "✓ ") {
		t.Errorf("apply printed %q, want the converge Succeeded", r.stdout)
	}
}

func TestRootKernelRunsActionsWithPrivilegeUserAsRunAs(t *testing.T) {
	w := rootWorld(t)
	w.allowRoot()
	home := filepath.Dir(w.repo)
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "bin", "ls"), []byte("#!/bin/sh\necho planted\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=$HOME/bin:$PATH\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Even when env.allow names it, the leave to run as root never reaches
	// a plugin.
	w.config("env: { allow: [UP1X_ALLOW_ROOT] }\n")
	if r := w.must("apply"); !strings.Contains(r.stdout, "✓ ") {
		t.Errorf("apply printed %q, want the converge Succeeded", r.stdout)
	}
	if log := w.runLog("command/hello"); !strings.Contains(log, "hello from up1x") {
		t.Errorf("hello: log %q", log)
	}

	// The program of an action with privilege user, and the plugin that
	// runs it, run as nobody, with no supplementary group, no capability
	// and no_new_privs.
	run, asked, log := w.approved("exec", "", "sh", "-c", "cat /proc/self/status; echo; echo parent; cat /proc/$PPID/status")
	if failure(run) != "" || asked {
		t.Fatalf("exec: failure %q, asked %t, log %q", failure(run), asked, log)
	}
	self, parent, _ := strings.Cut(log, "\nparent\n")
	for who, st := range map[string]map[string]string{"program": procStatus(self), "plugin": procStatus(parent)} {
		want := map[string]string{
			"Uid": "65534 65534 65534 65534", "Gid": "65534 65534 65534 65534", "Groups": "",
			"CapPrm": "0000000000000000", "CapEff": "0000000000000000", "CapAmb": "0000000000000000", "NoNewPrivs": "1",
		}
		for k, v := range want {
			if st[k] != v {
				t.Errorf("%s: %s = %q, want %q", who, k, st[k], v)
			}
		}
	}
	if _, _, log := w.approved("exec", "", "env"); strings.Contains(log, "UP1X_ALLOW_ROOT") || !strings.Contains(log, "PATH=") {
		t.Errorf("env of an action = %q, want no UP1X_ALLOW_ROOT", log)
	}
	// An approval says so before it runs.
	w.write("up1x.yaml", w.entry()+"  asks: { argv: [id, -u] }\npolicies: [{ name: ask, kind: Command, when: \"object.metadata.name == 'asks'\", approve: owner }]\n")
	w.must("apply")
	asks := w.awaited(w.up1x(nil, "run", "asks"))
	if r := w.up1x([]string{"UP1X_AGENT=1"}, "approve", asks); !strings.Contains(r.stderr, "\n  runs       as nobody; ") {
		t.Errorf("the approval shows %q, want that it runs as nobody", r.stderr)
	}
	if r := w.up1x(nil, "approve", asks); r.stdout != "65534\n" {
		t.Errorf("approve = %d %q %q, want the id of nobody", r.code, r.stdout, r.stderr)
	}
	// A program named without a path is never one that the user may
	// change, even where the PATH of the login shell of the user leads to
	// a folder that runAs can reach.
	if _, _, log := w.approved("exec", "", "ls", "/"); strings.Contains(log, "planted") || !strings.Contains(log, "usr") {
		t.Errorf("ls of an action = %q, want the ls of the system", log)
	}

	// An action with privilege root still asks for the approval of the
	// owner, but for no password, and runs as root without sudo, which
	// the container does not have.
	run, asked, log = w.approved("exec-root", "", "sh", "-c", "id -u; cat /proc/self/status")
	if failure(run) != "" || asked {
		t.Fatalf("exec-root: failure %q, asked %t, log %q", failure(run), asked, log)
	}
	if id, _, _ := strings.Cut(log, "\n"); id != "0" || procStatus(log)["NoNewPrivs"] != "0" {
		t.Errorf("exec-root log = %q, want root without no_new_privs", log)
	}
	// It has the HOME, USER and PATH of root, as sudo would set them, never
	// those of the user, and the variables of the Run.
	w.write("up1x.yaml", strings.Replace(w.entry(), "policies:", "  rootenv: { argv: [sh, -c, 'echo \"$HOME|$USER|$PATH|$(printenv TMPDIR || echo none)|$A\"'], env: { A: from-run }, privileged: true }\npolicies:", 1))
	w.must("apply")
	want := "/root|root|/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin|none|from-run\n"
	if run, _, log := w.approvedRun("", "command/rootenv"); failure(run) != "" || log != want {
		t.Errorf("root Command: failure %q, log %q, want %q", failure(run), log, want)
	}

	r := w.up1x(nil, "doctor")
	if r.code != 1 || !strings.Contains(r.stdout, "up1x runs as root") || !strings.Contains(r.stdout, "nobody (uid 65534, gid 65534)") {
		t.Errorf("doctor = %d %q, want a warning that names runAs", r.code, r.stdout)
	}
	// Without sudo there are no rules to suggest.
	if r := w.must("doctor", "--sudoers"); !strings.HasPrefix(r.stdout, "# up1x runs as root") || strings.Contains(r.stdout, "NOPASSWD") {
		t.Errorf("doctor --sudoers printed %q, want it to say that up1x runs as root", r.stdout)
	}
}

func TestRootKernelRefusesAnActionWhenRunAsCannotBeUsed(t *testing.T) {
	w := rootWorld(t)
	w.allowRoot()
	w.must("apply")
	w.stopKernel()
	w.config("runAs: up1x-no-such-user\n")
	ran := filepath.Join(t.TempDir(), "ran")
	run, _, log := w.approved("exec", "", "touch", ran)
	if failure(run) != "PrivilegeDropFailed" || !strings.Contains(fmt.Sprint(run["status"]), "privilege: root with traits in the root file") {
		t.Errorf("exec with a missing runAs: run %v, log %q", run, log)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
	r := w.up1x(nil, "doctor")
	if r.code != 1 || !strings.Contains(r.stdout, "up1x-no-such-user") {
		t.Errorf("doctor = %d %q, want a warning that runAs cannot be used", r.code, r.stdout)
	}
}

func TestRootKernelTellsOfAnUp1xThatRunAsCannotReach(t *testing.T) {
	w := rootWorld(t)
	w.allowRoot()
	if err := os.Chmod(filepath.Dir(w.program), 0o700); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(nil, "apply")
	if want := "the folder " + filepath.Dir(w.program) + ", mode 0700, is closed to user nobody"; r.code == 0 || !strings.Contains(r.stdout+r.stderr, want) {
		t.Errorf("apply = %d %q %q, want the probe to fail with %q", r.code, r.stdout, r.stderr, want)
	}
}

func TestRootIsRefusedInTheWorkspaceOfAnotherUser(t *testing.T) {
	w := rootWorld(t)
	// The configuration and the store of root stay root's.
	err := filepath.WalkDir(w.repo, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, 65534, 65534)
	})
	if err != nil {
		t.Fatal(err)
	}
	if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr, "run up1x without sudo") {
		t.Errorf("apply = %d %q, want root refused", r.code, r.stderr)
	}
	if r := w.up1x([]string{"UP1X_ALLOW_ROOT=1"}, "apply"); r.code == 0 || !strings.Contains(r.stderr, "another user") {
		t.Errorf("apply with UP1X_ALLOW_ROOT = %d %q, want the workspace of another user refused", r.code, r.stderr)
	}
	if w.kernelRuns() {
		t.Error("a kernel runs")
	}
}

func TestRootKernelRefusesAnUp1xThatOthersMayChange(t *testing.T) {
	w := rootWorld(t)
	w.allowRoot()
	// The up1x program starts every plugin as root: one in a folder that
	// others may write could be replaced by anyone, and one under a folder
	// that its group may write, as a /usr/local of mode 2775 and group
	// staff on Debian, by anyone in that group.
	staff, err := user.LookupGroupId("50")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		mode os.FileMode
		gid  int
		sub  string
		want string
	}{
		"its folder written by all":           {0o777, 0, "", ", mode 0777, may be written by group or others: by its group root and others"},
		"a folder above written by its group": {0o775 | os.ModeSetgid, 50, "bin", ", mode 0775, may be written by group or others: by its group " + staff.Name},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chown(dir, 0, tc.gid); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, tc.mode); err != nil {
				t.Fatal(err)
			}
			program := filepath.Join(dir, tc.sub, "up1x")
			copyFile(t, built.up1x, program, 0o755)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, program, "kernel")
			cmd.Dir = w.ws
			cmd.Env = w.env
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "the folder "+dir+tc.want) ||
				!strings.Contains(string(out), "install up1x in a folder that root owns and that only root may change, with every folder above it") {
				t.Errorf("kernel = %v %q, want it refused, naming %s and saying where to install up1x", err, out, dir)
			}
			if w.kernelRuns() {
				t.Error("a kernel runs")
			}
		})
	}
}
