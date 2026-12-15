package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
)

// The tests here run the real sudo behind the real kernel, with the user
// and the sudoers that test/sudo.sh makes.

func sudoWorld(t *testing.T) *world {
	t.Helper()
	if os.Getenv("UP1X_TEST_SUDO_PASSWORD") == "" {
		t.Skip("needs the container of make test-sudo")
	}
	return started(t)
}

// input is an Input of a Run.
type input struct {
	name, purpose, phase string
}

// inputs returns the Inputs of the Run named run.
func (w *world) inputs(run string) []input {
	w.t.Helper()
	var list struct {
		Items []struct {
			Metadata struct{ Name string }
			Spec     struct{ RunRef, Purpose string }
			Status   struct{ Phase string }
		}
	}
	if err := json.Unmarshal([]byte(w.must("get", "inputs", "-o", "json").stdout), &list); err != nil {
		w.t.Fatal(err)
	}
	var out []input
	for _, in := range list.Items {
		if in.Spec.RunRef == run {
			out = append(out, input{in.Metadata.Name, in.Spec.Purpose, in.Status.Phase})
		}
	}
	return out
}

// answer answers the Input named in, as the CLI does after its hidden prompt.
func (w *world) answer(in, value string) {
	w.t.Helper()
	loc, err := storeloc.Find(w.ws)
	if err != nil {
		w.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(w.t.Context(), 30*time.Second)
	defer cancel()
	c, err := daemon.Dial(ctx, loc)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(ctx, api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		w.t.Fatal(err)
	}
	if err := c.Call(ctx, api.MethodAnswer, api.AnswerParams{Input: in, Value: value}, nil); err != nil {
		w.t.Fatal(err)
	}
}

// root runs argv with exec-root, approves the Run and types password when
// the kernel asks for one. It returns the ended Run, whether the kernel
// asked, and the log.
func (w *world) root(password string, argv ...string) (run map[string]any, asked bool, log string) {
	w.t.Helper()
	return w.approved("exec-root", password, argv...)
}

// approved runs argv with the action of host/local, which waits for
// approval, approves the Run and types password when the kernel asks for
// one. It returns the ended Run, whether the kernel asked, and the log.
func (w *world) approved(action, password string, argv ...string) (run map[string]any, asked bool, log string) {
	w.t.Helper()
	return w.approvedRun(password, append([]string{"host/local", action, "--"}, argv...)...)
}

// approvedRun is approved for any arguments of up1x run.
func (w *world) approvedRun(password string, args ...string) (run map[string]any, asked bool, log string) {
	w.t.Helper()
	r := w.up1x(nil, append([]string{"run"}, args...)...)
	if r.code != 4 {
		w.t.Fatalf("run %q = %d %q %q, want it to wait for approval", args, r.code, r.stdout, r.stderr)
	}
	name := strings.TrimSpace(r.stdout[strings.LastIndex(r.stdout, "up1x approve ")+len("up1x approve "):])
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

// failure returns the reason of the error of run, or "".
func failure(run map[string]any) string {
	e, _ := run["status"].(map[string]any)["error"].(map[string]any)
	s, _ := e["reason"].(string)
	return s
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

func TestSudoTakesNoPasswordWhereTheUserSaysSo(t *testing.T) {
	w := sudoWorld(t)
	w.stopKernel()
	w.config("dev: { officialSources: [" + w.repo + "] }\nsudo: { nopasswd: [local] }\n")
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
