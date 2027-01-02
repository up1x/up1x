package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

// typist is a person at the terminal of an up1x command.
type typist struct {
	t      *testing.T
	cmd    *exec.Cmd
	master *os.File
	// terminal is the end of the program, and read is closed once all that came on the
	// screen is in out.
	terminal *os.File
	read     chan struct{}

	mu  sync.Mutex
	out strings.Builder
}

// openTerminal opens a new terminal, and returns the end of the person and that of the
// program.
func openTerminal(t *testing.T) (master, terminal *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	name, err := terminalOf(master)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err = os.OpenFile(name, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	return master, terminal
}

// onTerminal starts up1x in the workspace, at a terminal of its own.
func (w *world) onTerminal(args ...string) *typist {
	w.t.Helper()
	return w.typing(exec.CommandContext(w.t.Context(), built.up1x, args...))
}

// typing starts cmd in the workspace, at a terminal of its own.
func (w *world) typing(cmd *exec.Cmd) *typist {
	w.t.Helper()
	master, terminal := openTerminal(w.t)
	p := &typist{t: w.t, cmd: cmd, master: master, terminal: terminal, read: make(chan struct{})}
	p.cmd.Dir, p.cmd.Env = w.ws, w.env
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = terminal, terminal, terminal
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := p.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	// What a program wrote is read all the time, as one that ends waits for that on macOS.
	go func() {
		defer close(p.read)
		b := make([]byte, 4096)
		for {
			n, err := master.Read(b)
			p.mu.Lock()
			p.out.Write(b[:n])
			p.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	w.t.Cleanup(func() {
		_ = terminal.Close()
		_ = master.Close()
		<-p.read
	})
	return p
}

func (p *typist) screen() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.String()
}

// sees waits until text is on the screen.
func (p *typist) sees(text string) {
	p.t.Helper()
	for end := time.Now().Add(time.Minute); !strings.Contains(p.screen(), text); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			_ = p.cmd.Process.Kill()
			p.t.Fatalf("the screen has no %q:\n%s", text, p.screen())
		}
	}
}

// echoes reports whether the terminal shows what is typed.
func (p *typist) echoes() bool {
	p.t.Helper()
	st, err := unix.IoctlGetTermios(int(p.master.Fd()), getTermios)
	if err != nil {
		p.t.Fatal(err)
	}
	return st.Lflag&unix.ECHO != 0
}

// types types text.
func (p *typist) types(text string) {
	p.t.Helper()
	if _, err := p.master.WriteString(text); err != nil {
		p.t.Fatal(err)
	}
}

// ends waits for the command, and for all that it wrote to be on the screen, and returns
// its exit code. The terminal takes nothing more after that.
func (p *typist) ends() int {
	p.t.Helper()
	late := time.AfterFunc(time.Minute, func() { _ = p.cmd.Process.Kill() })
	err := p.cmd.Wait()
	if !late.Stop() {
		p.t.Fatalf("the command did not end:\n%s", p.screen())
	}
	if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		p.t.Fatal(err)
	}
	// The reader comes to the end once nobody has the end of the program open.
	_ = p.terminal.Close()
	select {
	case <-p.read:
	case <-time.After(time.Minute):
		p.t.Fatalf("something still holds the terminal:\n%s", p.screen())
	}
	return p.cmd.ProcessState.ExitCode()
}

const ctrlC, ctrlD = "\x03", "\x04"

func TestAnInterruptAtTheTrustQuestionEndsTheApply(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(*typist){
		"Ctrl+C":  func(p *typist) { p.types(ctrlC) },
		"SIGTERM": func(p *typist) { _ = p.cmd.Process.Signal(syscall.SIGTERM) },
		// These two are a no.
		"Enter":  func(p *typist) { p.types("\n") },
		"Ctrl+D": func(p *typist) { p.types(ctrlD) },
		// The first Ctrl+D ends no line, and only gives the program what is typed.
		"y without Enter": func(p *typist) { p.types("y" + ctrlD + ctrlD) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.fromOutside()
			p := w.onTerminal("apply")
			p.sees("[y/N]")
			stop(p)
			if code := p.ends(); code != 1 {
				t.Errorf("exit code = %d, want 1\n%s", code, p.screen())
			}
			const interrupted = "\r\n\x1b[31m✗\x1b[0m interrupted\r\n"
			if name == "Ctrl+C" || name == "SIGTERM" {
				p.sees(interrupted)
			} else if strings.Contains(p.screen(), interrupted) {
				t.Errorf("a no is told as an interrupt:\n%s", p.screen())
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(w.cfg), "trust.yaml")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("trust.yaml: %v, want none", err)
			}
			if _, err := os.Stat(filepath.Join(w.ws, "up1x.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("up1x.lock: %v, want none", err)
			}
		})
	}
}

func TestAnInterruptAtADeleteDeletesNothing(t *testing.T) {
	t.Parallel()
	w := started(t)
	p := w.onTerminal("delete", "--all")
	p.sees("[y/N]")
	p.types(ctrlC)
	if code := p.ends(); code != 1 {
		t.Errorf("exit code = %d, want 1\n%s", code, p.screen())
	}
	w.must("get", "command/hello")
}

func TestAnInterruptAtAnApprovalLeavesTheRunWaiting(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "commands:", "policies: [{ name: ask, kind: Command, action: run, approve: owner }]\ncommands:", 1))
	w.must("apply")
	run := w.awaited(w.up1x(nil, "run", "command/hello"))
	for _, args := range [][]string{{"approve", run}, {"run", "command/hello"}} {
		p := w.onTerminal(args...)
		p.sees(question)
		p.types(ctrlC)
		if code := p.ends(); code != 1 {
			t.Errorf("%s: exit code = %d, want 1\n%s", args[0], code, p.screen())
		}
	}
	if got := phaseOf(w.object("run/" + run)); got != "AwaitingInput" {
		t.Errorf("the Run is %s, want AwaitingInput", got)
	}
}

func TestApproveGoesOnAskingAtATerminalWhileStandardErrorGoesToAFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "commands:", "policies: [{ name: ask, kind: Command, action: run, approve: owner }]\n"+
		"workflows:\n  two:\n    steps:\n      - { name: a, ask: { type: text, prompt: \"First\" } }\n      - { name: b, ask: { type: text, prompt: \"Second\" } }\ncommands:", 1))
	w.must("apply")
	approve := func(run string) *typist {
		return w.typing(exec.CommandContext(t.Context(), "sh", "-c", `exec "$0" approve "$1" 2>errors`, built.up1x, run))
	}
	p := approve(w.awaited(w.up1x(nil, "run", "workflow/two")))
	for _, question := range []string{"First: ", "Second: "} {
		p.sees(question)
		p.types("answer\n")
	}
	if code := p.ends(); code != 0 {
		t.Errorf("approve of the Workflow = %d, want 0\n%s", code, p.screen())
	}
	// What the program prints comes there too, after the argv that is approved.
	p = approve(w.awaited(w.up1x(nil, "run", "command/hello")))
	p.sees(question)
	p.types("y\n")
	if code := p.ends(); code != 0 || strings.Count(p.screen(), "hello from up1x") != 2 {
		t.Errorf("approve of the Command = %d, want 0 and its output\n%s", code, p.screen())
	}
}

func TestAnInterruptAtAHiddenPromptBringsTheEchoBack(t *testing.T) {
	t.Parallel()
	w := started(t)
	w.write("up1x.yaml", w.entry()+"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: db }\nspec: { source: store, keys: [value] }\n")
	w.must("apply")
	p := w.onTerminal("secret", "set", "db")
	for end := time.Now().Add(time.Minute); p.echoes(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the prompt shows what is typed:\n%s", p.screen())
		}
	}
	p.types("half a val" + ctrlC)
	if code := p.ends(); code != 1 {
		t.Errorf("exit code = %d, want 1\n%s", code, p.screen())
	}
	if !p.echoes() {
		t.Error("the terminal no longer shows what is typed")
	}
	if got := w.must("get", "secret/db", "-o", "json").stdout; strings.Contains(got, `"setAt"`) {
		t.Errorf("the Secret has a value: %s", got)
	}
}

// TestAnInterruptBeforeAHiddenPromptReadsLeavesTheEchoOn asks with a context that ended
// already, so that the prompt ends before what reads the terminal turns its echo off.
func TestAnInterruptBeforeAHiddenPromptReadsLeavesTheEchoOn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("UP1X_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("contexts: { team: { url: \"https://127.0.0.1:1\" } }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 20 {
		master, terminal := openTerminal(t)
		p := &typist{t: t, master: master}
		var out strings.Builder
		if code := cli.Run(ctx, &cli.Env{Args: []string{"login", "team"}, Stdin: terminal, Stdout: io.Discard, Stderr: &out}); code != 1 || !strings.Contains(out.String(), "✗ interrupted") {
			t.Fatalf("login = %d %q, want it interrupted", code, out.String())
		}
		time.Sleep(20 * time.Millisecond) // for one that turns it off late
		if !p.echoes() {
			t.Fatal("the terminal does not show what is typed")
		}
		// Enter ends the read that is left.
		p.types("\n")
		_ = master.Close()
	}
}

func TestASecondInterruptEndsACommandThatDoesNotLook(t *testing.T) {
	t.Parallel()
	w := started(t)
	w.config("dev: { officialSources: [" + w.repo + "] }\n")
	cmd := exec.CommandContext(t.Context(), built.up1x, "secret", "set", "db")
	cmd.Dir, cmd.Env = w.ws, w.env
	in, err := cmd.StdinPipe() // which stays open
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	said, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// It warns of the development mode before it reads.
	if _, err := said.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	late := time.After(time.Minute)
	for {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-ended:
			if st, _ := cmd.ProcessState.Sys().(syscall.WaitStatus); st.Signal() != syscall.SIGINT {
				t.Errorf("the command ended with %v, want the interrupt to end it", err)
			}
			return
		case <-late:
			_ = cmd.Process.Kill()
			t.Fatal("the command goes on")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
