package cli_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
)

// newFleet makes a trusted workspace whose Policies deny the converge of m2 and
// ask first for that of m3. The converge of a machine does what test in its spec
// says.
func newFleet(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	w.write(machine, strings.Replace(files()[machine], "size: { type: integer } } }", "size: { type: integer }, test: { type: object } } }", 1), 0o600)
	w.fleet()
	w.must("trust")
	return w
}

// fleet writes the entry file of a workspace of newFleet, with a machine for each
// of specs, written <name>: <spec>.
func (w *ws) fleet(specs ...string) {
	w.t.Helper()
	entry, _, _ := strings.Cut(files()["up1x.yaml"], "---\n")
	entry += "policies:\n" +
		"  - { name: no-m2, kind: Machine, action: apply, when: \"object.metadata.name == 'm2'\", deny: \"m2 is \\e[31mclosed\" }\n" +
		"  - { name: ask-m3, kind: Machine, action: apply, when: \"object.metadata.name == 'm3'\", approve: owner }\n"
	for _, s := range specs {
		name, spec, _ := strings.Cut(s, ": ")
		entry += fmt.Sprintf("---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: %s }\nspec: %s\n", name, spec)
	}
	w.write("up1x.yaml", entry, 0o600)
}

func TestAnApplyShowsTheDiffAndTheResultOfEachObject(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	w.fleet("m1: { size: 1 }")
	w.must("apply")
	w.fleet("m1: { size: 5 }", "m2: { size: 1 }", "m3: { size: 1 }", "m4: { size: 1, test: { do: fail } }")
	dry := w.must("apply", "--dry-run").stdout
	const changes = "  + machine/m2\n  + machine/m3\n  + machine/m4\n  ~ machine/m1\n      size: 1 -> 5\n"
	want := regexp.MustCompile(`machine/m\d`).ReplaceAllString(changes, "$0               runs apply") + "\n✓ dry run: 3 to create, 1 to update\n"
	if dry != want {
		t.Errorf("apply --dry-run =\n%s\nwant\n%s", dry, want)
	}
	r := w.up1x(opts{}, "apply")
	if r.code != cli.ExitFailed || !strings.HasPrefix(r.stdout, changes+"\n  ✓ ") {
		t.Errorf("apply = %d %q, want 1 and the changes that the dry run told", r.code, r.stdout)
	}
	for _, want := range []string{
		"\n  ✓ machine/m1 apply ", "\n  ✗ machine/m2 apply               denied by Policy no-m2: m2 is ", "\n  ✗ machine/m4 apply ",
		"\n  ? machine/m3 apply               up1x approve ", "\n\n✗ applied: 3 created, 1 updated, 2 failed, 1 awaiting an answer\n",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("apply printed %q, want %q in it", r.stdout, want)
		}
	}
	if strings.Contains(r.stdout+r.stderr, "\x1b") || r.stderr != "" {
		t.Errorf("apply printed %q and %q, want the message of the Policy without its escape", r.stdout, r.stderr)
	}
	// An apply that only removes an object.
	w.fleet("m2: { size: 1 }", "m3: { size: 1 }", "m4: { size: 1 }")
	if r := w.up1x(opts{}, "apply"); !strings.Contains(r.stdout, "\n  ✓ machine/m1 remove ") || !strings.Contains(r.stdout, "\n\n✗ applied: 1 updated, 1 deleted, 1 failed, 1 awaiting an answer\n") {
		t.Errorf("apply = %q, want m1 deleted", r.stdout)
	}
}

func TestEscapesAreWrittenOnlyToATerminalOfAPersonWhoWantsThem(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	size := 1
	for _, tc := range []struct {
		name string
		opts opts
		want bool
	}{
		{"a terminal", opts{terminal: true, env: []string{"TERM=xterm", "NO_COLOR="}}, true},
		{"no terminal", opts{env: []string{"TERM=xterm", "NO_COLOR="}}, false},
		{"NO_COLOR", opts{terminal: true, env: []string{"TERM=xterm", "NO_COLOR=1"}}, false},
		{"a dumb terminal", opts{terminal: true, env: []string{"TERM=dumb", "NO_COLOR="}}, false},
		{"an agent", opts{terminal: true, env: []string{"TERM=xterm", "NO_COLOR=", "CLAUDECODE=1"}}, false},
	} {
		size++
		w.fleet(fmt.Sprintf("m1: { size: %d }", size), fmt.Sprintf("m2: { size: %d }", size))
		out := ""
		for _, args := range [][]string{{"apply", "--dry-run"}, {"apply"}, {"run", "machine/m1"}, {"get", "machines"}, {"doctor"}} {
			r := w.up1x(tc.opts, args...)
			out += r.stdout + r.stderr
		}
		if strings.Contains(out, "\x1b") != tc.want || !strings.Contains(out, "machine/m1") {
			t.Errorf("%s: printed %q, want escapes in it: %v", tc.name, out, tc.want)
		}
	}
	// What the API answers is never styled.
	for _, args := range [][]string{{"run", "machine/m1", "-o", "json"}, {"apply", "-o", "yaml"}, {"get", "machines", "-o", "json"}} {
		want := 0
		if args[0] == "apply" {
			want = cli.ExitDenied // that of m2
		}
		if r := w.up1x(opts{terminal: true, env: []string{"TERM=xterm", "NO_COLOR="}}, args...); r.code != want || strings.Contains(r.stdout+r.stderr, "\x1b") {
			t.Errorf("%v = %d %q %q, want no escapes", args, r.code, r.stdout, r.stderr)
		}
	}
}

func TestTheProgressOfRunsIsGoneBeforeAnApprovalIsAsked(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	gate := filepath.Join(t.TempDir(), "gate")
	w.fleet("m1: { size: 1, test: { do: wait, file: "+gate+" } }", "m3: { size: 1 }")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := w.command(ctx, opts{terminal: true, env: []string{"TERM=xterm", "NO_COLOR="}}, "apply", "-C", w.dir)
	cmd.Stdin = strings.NewReader("y\n")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var printed strings.Builder
	read := func(until string) {
		for b := make([]byte, 1); !strings.Contains(printed.String(), until); {
			if _, err := io.ReadFull(out, b); err != nil {
				t.Fatalf("apply printed %q, want %q in it: %v", printed.String(), until, err)
			}
			printed.Write(b)
		}
	}
	// m1 holds on, and m3 is told of beside it.
	read("● machine/m1 apply ")
	read("? machine/m3 apply ")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	read(question)
	shown := printed.String()
	last := max(strings.LastIndex(shown, "● machine/m1 apply "), strings.LastIndex(shown, "? machine/m3 apply "))
	if cleared := strings.LastIndex(shown, "\r\x1b[K"); cleared < last || !strings.Contains(shown[cleared:], " machine/m3 apply needs your approval") {
		t.Errorf("apply printed %q, want the progress cleared before the question", shown)
	}
	rest, err := io.ReadAll(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil || !strings.HasSuffix(string(rest), "applied: 2 created\n") {
		t.Errorf("apply ended %v with %q, want both made\n%s", err, rest, shown)
	}
}
