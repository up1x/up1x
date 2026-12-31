package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/storeloc"
)

// The tests here run the real sudo behind the real kernel, with the user
// and the sudoers that hack/test/sudo.sh makes.

func sudoWorld(t *testing.T) *world {
	t.Helper()
	if os.Getenv("UP1X_TEST_SUDO_PASSWORD") == "" {
		t.Skip("needs the container of make test-sudo")
	}
	return started(t)
}

// root runs argv with exec-root, approves the Run and types password when
// the kernel asks for one. It returns the ended Run, whether the kernel
// asked, and the log.
func (w *world) root(password string, argv ...string) (run map[string]any, asked bool, log string) {
	w.t.Helper()
	return w.approved("exec-root", password, argv...)
}

// approved runs argv with the action of host/local, approves the Run, but for exec, which
// a person is not asked about, and types password when the kernel asks for
// one. It returns the ended Run, whether the kernel asked, and the log.
func (w *world) approved(action, password string, argv ...string) (run map[string]any, asked bool, log string) {
	w.t.Helper()
	return w.approvedRun(password, append([]string{"host/local", action, "--"}, argv...)...)
}

// approvedRun is approved for any arguments of up1x run.
func (w *world) approvedRun(password string, args ...string) (run map[string]any, asked bool, log string) {
	w.t.Helper()
	r := w.up1x(nil, append([]string{"run"}, args...)...)
	typed := strings.HasPrefix(args[0], "host/") && !slices.Contains(args, "exec-root")
	if (r.code == 4) == typed {
		w.t.Fatalf("run %q = %d %q %q, want it to wait for approval: %t", args, r.code, r.stdout, r.stderr, !typed)
	}
	if typed {
		name := runName(w.t, r.stderr)
		return w.object("run/" + name), false, w.must("logs", name).stdout
	}
	name := awaited(w.t, r)
	for _, in := range w.inputs(name) {
		if in.phase != "Pending" {
			continue
		}
		if in.purpose == "privilege" {
			asked = true
			w.answer(in.name, password)
			continue
		}
		w.answer(in.name, "approve")
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		run = w.object("run/" + name)
		status, _ := run["status"].(map[string]any)
		switch status["phase"] {
		case "Succeeded", "Failed", "Denied", "Cancelled":
			return run, asked, w.must("logs", name).stdout
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("run %s is still %v; its Inputs are %v", name, status["phase"], w.inputs(name))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (w *world) wantRoot(password string, wantAsked bool) {
	w.t.Helper()
	run, asked, log := w.root(password, "id", "-u")
	if failure(run) != "" || strings.TrimSpace(log) != "0" || asked != wantAsked || password != "" && strings.Contains(fmt.Sprint(run, log), password) {
		w.t.Errorf("exec-root id -u: failure %q, log %q, asked %t, want 0 and asked %t", failure(run), log, asked, wantAsked)
	}
}

func TestSudoAsksForThePasswordOnce(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SUDO_PASSWORD")
	w := sudoWorld(t)
	// A wrong password is not kept.
	const wrong = "not-the-password-5512"
	if run, asked, log := w.root(wrong, "id", "-u"); failure(run) != "SudoPasswordWrong" || !asked || strings.Contains(fmt.Sprint(run, log), wrong) {
		t.Errorf("wrong password: run %v, asked %t, log %q", run, asked, log)
	}
	w.wantRoot(password, true)
	w.wantRoot("", false)
	if out := w.must("get", "runs", "-o", "json").stdout; strings.Contains(out, password) {
		t.Errorf("the Runs hold the password: %s", out)
	}
	// No file of the home of the test, the store among them, holds either
	// password.
	home := filepath.Dir(w.repo)
	var databases []string
	err := filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if d.Name() == storeloc.DatabaseFile && strings.HasPrefix(string(data), "SQLite format 3") {
			databases = append(databases, p)
		}
		if strings.Contains(string(data), password) || strings.Contains(string(data), wrong) {
			t.Errorf("%s holds a password", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(databases) != 1 {
		t.Errorf("stores under %s = %q, want the one of the workspace", home, databases)
	}
}

func TestSudoAsksForThePasswordOnceTheRunIsApprovedAtTheTerminal(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SUDO_PASSWORD")
	w := sudoWorld(t)
	for _, kv := range w.env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	run := awaited(t, w.up1x(nil, "run", "host/local", "exec-root", "--", "id", "-u"))
	v, _ := identity(nil)
	// approve is up1x approve at a terminal where a person types answer, and then the
	// password when it is asked for, and returns what was shown before that.
	approve := func(answer string) (code int, before, all string) {
		var out bytes.Buffer
		code = cli.Run(t.Context(), &cli.Env{
			Args: []string{"approve", "-C", w.ws, run}, Stdin: strings.NewReader(answer + "\n"), Stdout: &out, Stderr: &out,
			Environ: w.env, Version: v, Program: built.up1x, Terminal: func() bool { return true }, StdinTerminal: func() bool { return true },
			ReadHidden: func() ([]byte, error) {
				before = out.String()
				return []byte(password), nil
			},
		})
		return code, before, out.String()
	}
	if code, before, all := approve(""); code != 4 || before != "" || !strings.Contains(all, "why: it runs as root\n") {
		t.Errorf("approve left for later = %d %q, want 4 and no password asked for", code, all)
	}
	if code, before, all := approve("y"); code != 0 || strings.Count(before, question) != 1 || strings.Contains(all, password) {
		t.Errorf("approve answered yes = %d %q, want the password asked for after the question, and the Run to succeed", code, all)
	}
}

func TestSudoAsksForThePasswordThatIsLeftWhenApproveNamesNoRun(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SUDO_PASSWORD")
	w := sudoWorld(t)
	run := awaited(t, w.up1x(nil, "run", "host/local", "exec-root", "--", "id", "-u"))
	// Without a terminal the approval is given, and the password is left.
	if r := w.up1x(nil, "approve", run); r.code != 4 {
		t.Fatalf("approve without a terminal = %d %q %q, want 4 as the password is missing", r.code, r.stdout, r.stderr)
	}
	for _, kv := range w.env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	v, _ := identity(nil)
	var out bytes.Buffer
	hidden := 0
	code := cli.Run(t.Context(), &cli.Env{
		Args: []string{"approve", "-C", w.ws}, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out,
		Environ: w.env, Version: v, Program: built.up1x, Terminal: func() bool { return true }, StdinTerminal: func() bool { return true },
		ReadHidden: func() ([]byte, error) { hidden++; return []byte(password), nil },
	})
	if code != 0 || hidden != 1 || strings.Contains(out.String(), question) || strings.Contains(out.String(), password) {
		t.Errorf("approve = %d after %d passwords %q, want 0 after one, and no other question", code, hidden, out.String())
	}
	if got := phaseOf(w.object("run/" + run)); got != "Succeeded" {
		t.Errorf("the Run is %s, want Succeeded", got)
	}
}

func TestSudoInTheLoginPATHOfTheUserNeverGetsThePassword(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SUDO_PASSWORD")
	w := sudoWorld(t)
	w.stopKernel()
	// A program of the user puts a folder of theirs first in the PATH of
	// their login shell, with a sudo that notes what it gets.
	home := filepath.Dir(w.repo)
	planted := filepath.Join(home, "bin", "sudo")
	if err := os.MkdirAll(filepath.Dir(planted), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(planted, []byte("#!/bin/sh\n{ echo \"$*\"; cat; } >>\"$HOME/planted-ran\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=$HOME/bin:/usr/bin:/bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, log := w.approved("exec", "", "sh", "-c", `echo "$PATH"`); !strings.HasPrefix(log, filepath.Dir(planted)+":") {
		t.Fatalf("the PATH of the plugin is %q, want the folder of the user first", log)
	}
	w.wantRoot(password, true)
	if b, err := os.ReadFile(filepath.Join(home, "planted-ran")); err == nil {
		t.Errorf("the sudo of the user ran and read %q", b)
	}
}

func TestSudoAsksEveryTimeWithoutACache(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SUDO_PASSWORD")
	w := sudoWorld(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "project: { name: hello }", "project: { name: hello, privilege: { cache: 0 } }", 1))
	w.must("apply")
	w.wantRoot(password, true)
	w.wantRoot(password, true)
}

func TestSudoInACommandWithoutPrivilegesGetsNone(t *testing.T) {
	w := sudoWorld(t)
	w.write("up1x.yaml", w.entry()+"  climb: { argv: [sudo, -n, id, -un] }\n")
	w.must("apply")
	// The rules of the user let this program run without a password.
	if out, err := exec.CommandContext(t.Context(), "sudo", "-n", "id", "-un").Output(); err != nil || strings.TrimSpace(string(out)) != "root" {
		t.Fatalf("sudo -n id -un = %q, %v; want root", out, err)
	}
	if r := w.up1x(nil, "run", "climb"); r.code != 1 || !strings.Contains(r.stderr, "no new privileges") {
		t.Errorf("run = %d %q %q, want sudo refused, as no_new_privs is set", r.code, r.stdout, r.stderr)
	}
}

func TestSudoTakesNoPasswordWhereTheUserSaysSo(t *testing.T) {
	w := sudoWorld(t)
	w.stopKernel()
	w.config("sudo: { nopasswd: [local] }\n")
	if run, asked, log := w.root("", "id", "-un"); failure(run) != "" || asked || strings.TrimSpace(log) != "root" {
		t.Errorf("a NOPASSWD rule: failure %q, asked %t, log %q", failure(run), asked, log)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	if run, asked, _ := w.root("", "touch", ran); failure(run) != "SudoPasswordRequired" || asked {
		t.Errorf("a rule with a password: failure %q, asked %t", failure(run), asked)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the program ran")
	}
}

// TestSudoForAPartOfACompositionIsAskedForAtTheCommandThatWaitsForTheWhole runs an action
// that needs root through a kind that is built from others: the approval is that of the
// whole, and the password that of the part.
func TestSudoForAPartOfACompositionIsAskedForAtTheCommandThatWaitsForTheWhole(t *testing.T) {
	password := os.Getenv("UP1X_TEST_SUDO_PASSWORD")
	w := sudoWorld(t)
	w.write("pkgs/site/up1x-package.yaml", `package: { name: site, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.site.example.com }
spec:
  group: site.example.com
  names: { kind: Site, plural: sites, singular: site }
  shorthand: sites
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  compose:
    - { id: whoami, template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [id, -u], privileged: true } } }
  actions:
    - { name: look, steps: [{ name: whoami, target: compose/whoami, action: run }] }
`)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/site]\nsites: { blog: {} }\n")
	w.must("apply")

	// Without a terminal the command ends once only the password is missing.
	whole := awaited(t, w.up1x(nil, "run", "site/blog", "look"))
	r := w.up1x(nil, "approve", whole)
	part := awaited(t, r)
	if part == whole || !strings.Contains(r.stderr, "Site/blog look Running (run/…") {
		t.Fatalf("approve = %d %q %q, want it to end with the part that awaits the password", r.code, r.stdout, r.stderr)
	}
	w.must("cancel", whole)

	for _, kv := range w.env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	v, _ := identity(nil)
	var out bytes.Buffer
	hidden := 0
	code := cli.Run(t.Context(), &cli.Env{
		Args: []string{"run", "-C", w.ws, "site/blog", "look"}, Stdin: strings.NewReader("y\n"), Stdout: &out, Stderr: &out,
		Environ: w.env, Version: v, Program: built.up1x, Terminal: func() bool { return true }, StdinTerminal: func() bool { return true },
		ReadHidden: func() ([]byte, error) { hidden++; return []byte(password), nil },
	})
	if code != 0 || hidden != 1 || strings.Contains(out.String(), password) || !strings.Contains(out.String(), "Site/blog look \x1b[32mSucceeded") {
		t.Errorf("run at a terminal = %d %q, want the password asked for once and the Run to succeed", code, out.String())
	}
}

func TestSudoGivesACommandItsArgumentsAndSecretInput(t *testing.T) {
	w := sudoWorld(t)
	w.write("up1x.yaml", strings.TrimRight(w.entry(), "\n")+deep+"    privileged: true\n")
	w.must("apply")
	w.wantDeep(os.Getenv("UP1X_TEST_SUDO_PASSWORD"), true)
}

// deep is a Command that prints its arguments, whether it got the password hunter2-value,
// and leaked when an argument of any program holds it.
const deep = `
  deep:
    inputs: { properties: { args: { type: array, items: { type: string }, x-up1x-args: true }, password: { type: string, x-up1x-sensitive: true } } }
    script: |
      printf '<%s>' "$@"
      [ "$UP1X_INPUT_PASSWORD" = "hunter2-""value" ] && echo right
      case $(cat /proc/[0-9]*/cmdline 2>/dev/null | tr '\000' ' ') in *"$UP1X_INPUT_PASSWORD"*) echo leaked;; esac
`

// wantDeep runs deep, which typed gives the password of sudo, or nothing when it runs as
// the user, and checks what it printed and that only the program got its secret input.
func (w *world) wantDeep(typed string, root bool) {
	w.t.Helper()
	w.write("in.yaml", "password: hunter2-value\nargs: [\"it's\", \"$(id)\", \"a\\nb\"]\n")
	log := ""
	if root {
		var run map[string]any
		run, _, log = w.approvedRun(typed, "deep", "--inputs", "in.yaml")
		log = w.logOf(run, log)
	} else {
		log = strings.TrimSpace(w.must("run", "deep", "--inputs", "in.yaml").stdout)
	}
	if want := "<it's><$(id)><a\nb>right"; log != want {
		w.t.Errorf("the Command printed %q, want %q", log, want)
	}
	w.wantNotKept("hunter2-value")
}
