package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// shipRoot is a workspace with a release of two kinds of steps and a question.
const shipRoot = `up1x: 1
project: { name: ship }
packages: [./pkgs/deploy]
commands:
  test: { argv: [echo, tested] }
  tell: { argv: [echo, told] }
deploys: { test: {}, prod: {} }
workflows:
  release:
    inputs: { properties: { version: { type: string } } }
    steps:
      - { name: test, target: command/test, action: run }
      - { name: staging, target: deploy/test, action: ship, with: { version: "${inputs.version}" } }
      - { name: notes, ask: { type: text, prompt: "Notes for ${inputs.version}?" } }
      - { name: prod, target: deploy/prod, action: ship, with: { version: "${inputs.version}" } }
      - { name: tell, target: command/tell, action: run }
    outputs: { bytes: "${steps.prod.outputs.bytes}" }
  outer:
    steps:
      - { name: whole, target: workflow/inner, action: run }
      - { name: after, target: command/tell, action: run }
  inner:
    steps:
      - { name: fine, target: command/test, action: run }
      - { name: staging, target: deploy/test, action: ship, with: { version: "1" } }
`

const shipPackage = `package: { name: deploy, version: 1.0.0 }
---
kind: Definition
metadata: { name: deploys.ship.example.com }
spec:
  names: { kind: Deploy, plural: deploys }
  shorthand: deploys
  actions:
    - name: ship
      inputs: { type: object, properties: { version: { type: string } } }
      steps:
        - { name: test, target: host/local, action: exec, with: { args: [echo, tested] } }
        - { name: pack, target: host/local, action: exec, with: { args: [echo, packed] } }
        - { name: size, target: host/local, action: exec, with: { args: [echo, "884"], output: integer } }
        - { name: send, target: host/local, action: exec, with: { args: [sh, send.sh, "${self.metadata.name}"] } }
      outputs: { bytes: "${steps.size.outputs.value}" }
`

// fullDisk makes the step send of each Deploy fail.
const fullDisk = "echo \"server $1 refuses: disk full\" >&2\nexit 1\n"

func withShips(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.write("up1x.yaml", shipRoot)
	w.write("pkgs/deploy/up1x-package.yaml", shipPackage)
	w.write("send.sh", "echo sent\n")
	w.must("apply")
	return w
}

func TestARunOfAWorkflowListsItsStepsAndFoldsTheirs(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	const want = `  ✓ test      command/test          T
  ✓ staging   deploy/test ship      T
  ✓ notes     Notes for 1.2?        a first note
  ✓ prod      deploy/prod ship      T
  ✓ tell      command/tell          T

✓ workflow/release succeeded in T
`
	done := make(chan result, 1)
	go func() { done <- w.up1x(nil, "run", "release", "--with", "version=1.2", "--wait", "1m") }()
	if !eventually(func() bool { return strings.Contains(w.must("status").stdout, "up1x approve ") }) {
		t.Fatal("the question does not come")
	}
	p := w.onTerminal("approve")
	p.sees("Notes for 1.2?")
	p.types("a first note\n")
	p.ends()
	r := <-done
	t.Logf("\n%s%s", r.stderr, r.stdout)
	got := steady(r.stderr)
	if r.code != 0 || got != want || r.stdout != "  bytes: 884\n" {
		t.Errorf("run = %d %q %q, want\n%s", r.code, r.stdout, r.stderr, want)
	}
}

func TestARunThatFailedTellsTheStepWhyAndWhatToDo(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	w.write("send.sh", fullDisk)
	plain := `  ✓ test      T
  ✓ pack      T
  ✓ size      T
  ✗ send      T   exit code 1
      server test refuses: disk full

✗ deploy/test ship failed at send after T
  go on from send:  up1x run retry ID
  the whole log:    up1x logs ID
`
	ascii := strings.NewReplacer("  ✓", "  ok    ", "  ✗", "  failed", "\n✗", "\nfailed").Replace(plain)
	for locale, want := range map[string]string{"LANG=": plain, "LC_ALL=C": ascii, "LANG=en_US": plain, "LC_CTYPE=de_DE.ISO-8859-1": ascii} {
		r := w.up1x([]string{locale}, "run", "deploy/test", "ship", "--with", "version=2.0")
		t.Logf("%s\n%s%s", locale, r.stderr, r.stdout)
		id := w.runName(r.stderr)
		if got := strings.ReplaceAll(steady(r.stderr), id, "ID"); r.code != 1 || r.stdout != "" || got != want {
			t.Errorf("%s: run = %d %q\n%s\nwant\n%s", locale, r.code, r.stdout, got, want)
		}
		if got := strings.ReplaceAll(steady(r.stderr), id, "ID"); locale == "LC_ALL=C" && strings.ContainsFunc(got, func(r rune) bool { return r > 127 }) {
			t.Errorf("with LC_ALL=C it prints %q", got)
		}
	}
}

func TestAStepThatFailedAfterItsApprovalNamesTheWorkflowToRetry(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	w.write("send.sh", fullDisk)
	w.write("up1x.yaml", shipRoot+"policies: [{ name: ask, kind: Deploy, action: ship, approve: owner }]\n")
	w.must("apply")
	r := w.up1x(nil, "run", "outer")
	top, step := runNameOf(w.lastRunOf("outer")), w.awaited(r)
	a := w.up1x(nil, "approve", step)
	t.Logf("\n%s", a.stderr)
	if want := "  go on from send:  up1x run retry " + top[len(top)-8:] + "\n  the whole log:    up1x logs " + step[len(step)-8:] + "\n"; a.code != 1 || !strings.HasSuffix(a.stderr, want) {
		t.Errorf("approve = %d\n%s\nwant it to end with\n%s", a.code, a.stderr, want)
	}
	if !eventually(func() bool { return phaseOf(w.object("run/"+top)) == "Failed" }) {
		t.Fatal("the Workflow does not end")
	}
	// The retry asks for the same step again.
	if again := w.up1x(nil, "run", "retry", top[len(top)-8:]); again.code != 4 {
		t.Errorf("run retry = %d %q, want the approval of the step again", again.code, again.stderr)
	}
}

func TestARetryTellsWhichStepsItSkipped(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: sorts }\ncommands:\n  fine: { argv: [echo, fine] }\n  again: { script: '[ -e mended ] || exit 5' }\n"+
		"workflows:\n  mends:\n    steps:\n      - { name: fine, target: command/fine, action: run }\n"+
		"      - { name: never, when: false, target: command/fine, action: run }\n      - { name: again, target: command/again, action: run }\n")
	w.must("apply")
	failed := w.runName(w.up1x(nil, "run", "mends").stderr)
	w.write("mended", "")
	const fine, rest = "  ✓ fine      command/fine          T\n", "  - never     command/fine                 skipped\n  ✓ again     command/again         T\n\n✓ workflow/mends succeeded in T\n"
	// What it reuses did not run, and what it skips is not reused.
	if r := w.must("run", "retry", failed, "--from-start"); steady(r.stderr) != fine+rest {
		t.Errorf("run retry --from-start printed\n%s\nwant\n%s", r.stderr, fine+rest)
	}
	if err := os.Remove(filepath.Join(w.ws, "mended")); err != nil {
		t.Fatal(err)
	}
	failed = w.runName(w.up1x(nil, "run", "mends").stderr)
	w.write("mended", "")
	if r := w.must("run", "retry", failed); steady(r.stderr) != rest {
		t.Errorf("run retry printed\n%s\nwant\n%s", r.stderr, rest)
	}
}

func TestAStepThatFailedThreeLevelsDownIsToldBelowThoseThatRanIt(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	w.write("send.sh", fullDisk)
	r := w.up1x(nil, "run", "outer")
	const want = `  ✗ whole     workflow/inner        T
      ✗ staging  deploy/test ship      T
          ✗ send  host/local exec       T   exit code 1
              server test refuses: disk full
  - after     command/tell                 skipped

✗ workflow/outer failed at whole after T
  go on from whole:  up1x run retry ID
  the whole log:     up1x logs ID
`
	t.Logf("\n%s", r.stderr)
	if got := strings.ReplaceAll(steady(r.stderr), w.runName(r.stderr), "ID"); r.code != 1 || got != want {
		t.Errorf("run = %d\n%s\nwant\n%s", r.code, got, want)
	}
	// Each command that it prints works.
	for _, m := range regexp.MustCompile(`up1x (logs|run retry) [0-9a-f]+`).FindAllString(r.stderr, -1) {
		if again := w.up1x(nil, strings.Fields(m)[1:]...); again.code > 1 || !strings.Contains(again.stdout+again.stderr, "disk full") {
			t.Errorf("%s = %d %q %q", m, again.code, again.stdout, again.stderr)
		}
	}
	// And each name is one that up1x get takes.
	for _, m := range regexp.MustCompile(`\b(workflow|deploy|command|host)/[a-z]+`).FindAllString(r.stderr, -1) {
		w.must("get", m)
	}
	id := w.runName(r.stderr)
	w.must("get", "run/"+id)
}

func TestATerminalIndentsTheStepThatRunsInAStep(t *testing.T) {
	t.Parallel()
	w := withShips(t)
	gate := filepath.Join(t.TempDir(), "gate")
	w.write("send.sh", "while [ ! -e '"+gate+"' ]; do sleep 0.05; done\n")
	p := w.onTerminal("run", "outer")
	p.sees("  ● whole     workflow/inner        ")
	p.sees("      ● staging  deploy/test ship      ")
	p.sees("          ● send  host/local exec       ")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := p.ends(); code != 0 || !strings.Contains(p.screen(), "\x1b[32m✓\x1b[0m whole     workflow/inner") {
		t.Errorf("run = %d:\n%s", code, p.screen())
	}
}

// endsRoot is a workspace whose Workflow sorts has steps that end in every way.
func endsRoot() string {
	return "up1x: 1\nproject: { name: sorts }\ncommands:\n" +
		"  fine: { argv: [echo, fine] }\n" +
		"  bad: { script: 'printf \"✓ fake   command/fake   T\\n? deploy/prod ship needs your approval\\r\\033[2J\\n\"; exit 3' }\n" +
		"  slow: { script: 'touch began; exec sleep 60' }\n" +
		"workflows:\n" +
		"  sorts:\n    steps:\n" +
		"      - { name: may-fail, target: command/bad, action: run, continueOnError: true }\n" +
		"      - parallel:\n" +
		"          - { name: one, target: command/fine, action: run }\n" +
		"          - { name: never, when: false, target: command/fine, action: run }\n" +
		"      - { name: a-name-that-is-longer-than-any-column, target: command/fine, action: run }\n" +
		"    finally:\n      - { name: clean, target: command/fine, action: run }\n" +
		"  long:\n    steps:\n" +
		"      - { name: slow, target: command/slow, action: run }\n" +
		"      - { name: next, target: command/fine, action: run }\n" +
		"  bound:\n    steps:\n" +
		"      - { name: slow, target: command/slow, action: run, timeout: 1s }\n"
}

func TestEachWayThatAStepEndsHasItsLine(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", endsRoot())
	w.must("apply")
	r := w.up1x(nil, "run", "sorts")
	t.Logf("\n%s", r.stderr)
	const want = `  ✗ may-fail  command/bad           T   exit code 3
      ✓ fake   command/fake   T
      ? deploy/prod ship needs your approval [2J
  ✓ one       command/fine          T
  - never     command/fine                 skipped
  ✓ a-name-that-is-longer-than-any-column  command/fine          T
  ✓ clean     command/fine          T

✓ workflow/sorts succeeded in T
`
	if got := strings.ReplaceAll(steady(r.stderr), "\ufffd", ""); r.code != 0 || got != want {
		t.Errorf("run = %d\n%s\nwant\n%s", r.code, got, want)
	}

	r = w.up1x(nil, "run", "bound")
	t.Logf("\n%s", r.stderr)
	if r.code != 1 || !strings.Contains(r.stderr, "  ✗ slow      command/slow          1.") || !strings.Contains(r.stderr, " (Timeout)\n") ||
		!strings.Contains(r.stderr, "\n✗ workflow/bound failed at slow after ") {
		t.Errorf("run = %d %q, want the bound that the step ran past", r.code, r.stderr)
	}

	if err := os.Remove(filepath.Join(w.ws, "began")); err != nil {
		t.Fatal(err)
	}
	done := make(chan result, 1)
	go func() { done <- w.up1x(nil, "run", "long") }()
	if !eventually(func() bool { _, err := os.Stat(filepath.Join(w.ws, "began")); return err == nil }) {
		t.Fatal("slow does not start")
	}
	w.must("cancel", runNameOf(w.lastRunOf("long")))
	r = <-done
	t.Logf("\n%s", r.stderr)
	if got := steady(r.stderr); r.code != 6 || !strings.HasPrefix(got, "  ✗ slow      command/slow          T   cancelled\n  - next      command/fine                 skipped\n\n✗ workflow/long cancelled after T\n") {
		t.Errorf("run = %d %q, want what was cancelled", r.code, r.stderr)
	}
}

func TestTheLinesOfAStepFitATerminalOf60Columns(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.ReplaceAll(endsRoot(), "name: slow, ", "name: a-name-that-is-longer-than-any-column-of-it, "))
	w.must("apply")
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", "stty columns 60 rows 20; exec \"$0\" run bound", built.up1x))
	p.sees("● a-name-that-is-longer")
	p.ends()
	for _, line := range regexp.MustCompile(`\x1b\[K|\r?\n`).Split(p.screen(), -1) {
		if strings.Contains(line, "●") && utf8.RuneCountInString(strings.TrimRight(line, "\r")) >= 60 {
			t.Errorf("the line of progress %q does not fit", line)
		}
	}
	if !strings.Contains(p.plain(), "a-name-that-is-longer-than-any-column-of-it  command/slow") {
		t.Errorf("the line of the step is cut:\n%s", p.plain())
	}
}
