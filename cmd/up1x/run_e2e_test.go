package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// scripted is a started world with a Command for each of scripts, which runs
// without an approval.
func scripted(t *testing.T, scripts map[string]string) *world {
	t.Helper()
	w := newWorld(t)
	head, _, _ := strings.Cut(w.entry(), "commands:")
	var b strings.Builder
	for name, script := range scripts {
		quoted, err := json.Marshal(script)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "  %s: { script: %s }\n", name, quoted)
	}
	w.write("up1x.yaml", head+"policies: [{ name: free, kind: Command, action: run, allow: true }]\ncommands:\n"+b.String())
	w.must("apply")
	return w
}

func TestRunPrintsWhatTheProgramWroteAloneOnStandardOutput(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{
		"hello":  "echo hello from up1x",
		"broken": "echo out; echo err >&2; exit 3",
		// The escapes of a program are its own, as when it is run by itself.
		"colors": `printf '\033[31mred\033[0m\n'`,
		"many":   "i=0; while [ $i -lt 5000 ]; do echo line $i of the output of the program; i=$((i+1)); done",
	})
	if r := w.must("run", "command/hello"); r.stdout != "hello from up1x\n" || !strings.Contains(r.stderr, "✓ command/hello succeeded") {
		t.Errorf("run = %q %q, want the output of the program alone on standard output", r.stdout, r.stderr)
	}
	r := w.up1x(nil, "run", "command/broken")
	if r.code != 1 || r.stdout != "out\n" || !strings.HasPrefix(r.stderr, "err\n") || !strings.Contains(r.stderr, "\n✗ command/broken failed after ") {
		t.Errorf("run of what fails = %d %q %q, want 1, each output in its place and the error", r.code, r.stdout, r.stderr)
	}
	if strings.Contains(r.stderr, "next:") {
		t.Errorf("run without a terminal printed %q, want no hint", r.stderr)
	}
	if again := w.up1x(nil, "run", "retry", w.runName(r.stderr)); again.code != 1 || again.stdout != "out\n" {
		t.Errorf("run retry = %d %q %q, want the output of the program", again.code, again.stdout, again.stderr)
	}
	if r := w.must("run", "command/colors"); r.stdout != "\x1b[31mred\x1b[0m\n" {
		t.Errorf("run = %q, want the output as the program wrote it", r.stdout)
	}
	if r := w.must("run", "command/many"); strings.Count(r.stdout, "\n") != 5000 || !strings.HasSuffix(r.stdout, "line 4999 of the output of the program\n") {
		t.Errorf("run printed %d lines, want all 5000", strings.Count(r.stdout, "\n"))
	}
	r = w.must("run", "command/hello", "-o", "json")
	var run struct{ Phase, Log string }
	if err := json.Unmarshal([]byte(r.stdout), &run); err != nil || run.Phase != "Succeeded" || run.Log != "hello from up1x\n" || r.stderr != "" {
		t.Errorf("run -o json = %q %q, %v; want the Run alone", r.stdout, r.stderr, err)
	}
}

func TestRunPrintsWhatTheProgramWritesWhileItRuns(t *testing.T) {
	t.Parallel()
	gate := filepath.Join(t.TempDir(), "gate")
	w := scripted(t, map[string]string{"slow": "echo first; while [ ! -e '" + gate + "' ]; do sleep 0.05; done; echo last"})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, built.up1x, "run", "command/slow")
	cmd.Dir, cmd.Env = w.ws, w.env
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The program ends only once its first line was seen here.
	lines := bufio.NewScanner(out)
	if !lines.Scan() || lines.Text() != "first" {
		t.Errorf("run printed %q first, want the first line", lines.Text())
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !lines.Scan() || lines.Text() != "last" || lines.Scan() {
		t.Errorf("run printed %q, want the last line and nothing after it", lines.Text())
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("run = %v, want it to succeed", err)
	}
}

func TestApprovePrintsWhatRunPrints(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{
		"works":  "echo out; echo err >&2",
		"broken": "echo out; echo err >&2; exit 3",
	})
	agent := []string{"UP1X_AGENT=1"}
	// ended is what the command says at the end of a Run, whose name and time differ.
	ended := func(r result) string {
		_, after, _ := strings.Cut(r.stderr, "err\n")
		return regexp.MustCompile(`[0-9.]+m?s|[0-9a-f]{8}`).ReplaceAllString(after, "")
	}
	for _, name := range []string{"works", "broken"} {
		ran := w.up1x(nil, "run", "command/"+name)
		if ran.stdout != "out\n" || !strings.HasPrefix(ran.stderr, "err\n") {
			t.Fatalf("run %s = %d %q %q", name, ran.code, ran.stdout, ran.stderr)
		}
		run := w.awaited(w.up1x(agent, "run", "command/"+name))
		if r := w.up1x(agent, "approve", run); r.code != 3 || strings.Contains(r.stdout+r.stderr, "err\n") {
			t.Errorf("approve by an agent = %d %q %q, want a refusal", r.code, r.stdout, r.stderr)
		}
		r := w.up1x(nil, "approve", run)
		if r.code != ran.code || r.stdout != ran.stdout || !strings.Contains(r.stderr, "err\n") || ended(r) != ended(ran) {
			t.Errorf("approve %s = %d %q %q, want what run gave: %d %q %q", name, r.code, r.stdout, r.stderr, ran.code, ran.stdout, ran.stderr)
		}

		run = w.awaited(w.up1x(agent, "run", "command/"+name))
		p := w.onTerminal("approve", run)
		p.sees(question)
		p.types("\n")
		if code := p.ends(); code != 4 || strings.Contains(p.screen(), "out\r\n") {
			t.Errorf("approve %s left for later = %d, want 4 and nothing of the program:\n%s", name, code, p.screen())
		}
		p = w.onTerminal("approve", run)
		p.sees(question)
		p.types("y\n")
		p.sees(" command/" + name + " ")
		if code := p.ends(); code != ran.code || !strings.Contains(p.screen(), "out\r\n") || !strings.Contains(p.screen(), "err\r\n") {
			t.Errorf("approve %s at a terminal = %d, want %d and the output:\n%s", name, code, ran.code, p.screen())
		}
	}
}

func TestApproveAsksAlsoWhenItsStandardErrorIsAFile(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{"works": "echo out"})
	run := w.awaited(w.up1x([]string{"UP1X_AGENT=1"}, "run", "command/works"))
	p := w.typing(exec.CommandContext(t.Context(), "sh", "-c", `"$0" approve "$1" 2>/dev/null`, built.up1x, run))
	p.sees(question)
	p.types("n\n")
	if code, phase := p.ends(), phaseOf(w.object("run/"+run)); code != 3 || phase != "Denied" {
		t.Errorf("approve answered with a no = %d and the Run is %s, want 3 and Denied:\n%s", code, phase, p.screen())
	}
}

func TestAProgramThatIsNotApprovedNeverRuns(t *testing.T) {
	t.Parallel()
	ran := filepath.Join(t.TempDir(), "ran")
	w := scripted(t, map[string]string{"marks": "touch '" + ran + "'"})
	agent := []string{"UP1X_AGENT=1"}
	for typed, want := range map[string]struct {
		code  int
		phase string
	}{"n\n": {3, "Denied"}, "\n": {4, "AwaitingInput"}, ctrlD: {4, "AwaitingInput"}, "y" + ctrlD + ctrlD: {4, "AwaitingInput"}} {
		run := w.awaited(w.up1x(agent, "run", "command/marks"))
		p := w.onTerminal("approve", run)
		p.sees(question)
		p.types(typed)
		if code, phase := p.ends(), phaseOf(w.object("run/"+run)); code != want.code || phase != want.phase {
			t.Errorf("approve answered %q = %d and the Run is %s, want %d and %s:\n%s", typed, code, phase, want.code, want.phase, p.screen())
		}
		if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the program ran after the answer %q", typed)
		}
	}
}

func TestARunApprovedElsewhereWhileTheQuestionIsOpenIsFollowed(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{"works": "echo out"})
	run := w.awaited(w.up1x([]string{"UP1X_AGENT=1"}, "run", "command/works"))
	p := w.onTerminal("approve", run)
	p.sees(question)
	w.must("approve", run)
	p.types("\n")
	if code := p.ends(); code != 0 || !strings.Contains(p.screen(), "✓\x1b[0m command/works succeeded") || strings.Contains(p.screen(), "awaits approval") {
		t.Errorf("approve left for later = %d, want how the Run ended meanwhile:\n%s", code, p.screen())
	}
}

func TestTheApprovalOfACommandShowsItsScriptAndIsAskedOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	head, _, _ := strings.Cut(w.entry(), "commands:")
	entry := func(script string) string {
		return head + "policies: [{ name: ask, kind: Command, action: run, approve: owner }]\ncommands:\n" +
			"  reset:\n    interpreter: [sh]\n    env: { WHERE: here }\n    script: |\n      echo first\n      " + script + "\n"
	}
	w.write("up1x.yaml", entry("echo second"))
	w.must("apply")
	run := w.awaited(w.up1x(nil, "run", "command/reset"))
	var list struct {
		Items []struct {
			Spec struct {
				Policies []string
				Plan     map[string]any
			}
		}
	}
	if err := json.Unmarshal([]byte(w.must("get", "inputs", "-o", "json").stdout), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || !slices.Equal(list.Items[0].Spec.Policies, []string{"ask"}) {
		t.Fatalf("Inputs = %+v, want one that names the Policy", list.Items)
	}
	r := w.must("approve", run)
	if !strings.Contains(r.stderr, "  spec       env:\n               WHERE: \"here\"\n") || !strings.Contains(r.stderr, "\n             script:\n               | echo first\n               | echo second\n") {
		t.Errorf("approve printed %q, want the script as it is and its environment", r.stderr)
	}
	// What was asked about is what runs: another script takes another approval.
	run = w.awaited(w.up1x(nil, "run", "command/reset"))
	w.write("up1x.yaml", entry("rm -rf data"))
	w.must("apply")
	if r := w.up1x(nil, "approve", run); r.code == 0 {
		t.Errorf("approve after the script changed = 0 %q, want a refusal", r.stdout)
	}
	if got := phaseOf(w.object("run/" + run)); got != "Stale" {
		t.Errorf("the Run is %s after the script changed, want Stale", got)
	}
}

func TestAMistypedFieldIsToldOnceWithItsLine(t *testing.T) {
	t.Parallel()
	w := started(t)
	w.write("up1x.yaml", w.entry()+"  wrong:\n    argv: [echo]\n    scrpt: x\n")
	line := strings.Count(w.entry(), "\n")
	for _, args := range [][]string{{"apply"}, {"apply", "--dry-run"}} {
		r := w.up1x(nil, args...)
		// What is under a mistyped name may be a secret, so the line is not shown.
		if want := fmt.Sprintf("✗ up1x.yaml:%d:5  command/wrong: /spec/scrpt: unknown field \"scrpt\"; did you mean \"script\"?\n\n  nothing was applied (InvalidSpec)\n", line); r.code != 2 || r.stderr != want {
			t.Errorf("%v = %d %q, want 2 and %q", args, r.code, r.stderr, want)
		}
	}
	w.write("up1x.yaml", strings.Replace(w.entry(), "commands:", "command:", 1))
	if r := w.up1x(nil, "apply"); r.code != 2 || strings.Count(r.stderr, "command\"; did you mean \"commands\"?") != 1 || strings.Contains(r.stderr, "problems:") {
		t.Errorf("apply = %d %q, want the key told once", r.code, r.stderr)
	}
	if r := w.up1x(nil, "get", "comands"); r.code != 2 || !strings.Contains(r.stderr, "did you mean \"commands\"?") && !strings.Contains(r.stderr, "did you mean \"command\"?") {
		t.Errorf("get of a kind mistyped = %d %q, want a suggestion", r.code, r.stderr)
	}
}

func TestRunFailsWhenItsOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	w := scripted(t, map[string]string{"hello": "echo hello"})
	// A file that is open to be read only takes no output, as a full disk does.
	out, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	for _, args := range [][]string{{"run", "command/hello"}, {"logs", ""}} {
		if args[0] == "logs" {
			args[1] = runNameOf(w.lastRunOf("hello"))
		}
		cmd := exec.CommandContext(t.Context(), built.up1x, args...)
		var told strings.Builder
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = w.ws, w.env, out, &told
		if err := cmd.Run(); cmd.ProcessState.ExitCode() != 1 || !strings.Contains(told.String(), "✗ print the log of ") {
			t.Errorf("%v = %v %q, want 1 and why", args, err, told.String())
		}
	}
	// The Run goes on without the command.
	if !eventually(func() bool { return phaseOf(w.lastRunOf("hello")) == "Succeeded" }) {
		t.Errorf("the Run is %s, want Succeeded", phaseOf(w.lastRunOf("hello")))
	}
}

// lastRunOf returns the newest Run of command/<name>.
func (w *world) lastRunOf(name string) map[string]any {
	w.t.Helper()
	var list struct{ Items []map[string]any }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
		w.t.Fatal(err)
	}
	var last map[string]any
	for _, r := range list.Items {
		target, _ := r["spec"].(map[string]any)["target"].(map[string]any)
		if target["name"] == name && (last == nil || runNameOf(r) > runNameOf(last)) {
			last = r
		}
	}
	return last
}

func TestAnApplyPrintsAChangeOnceUnderTheObjectThatItMakes(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/notes/up1x-package.yaml", "package: { name: notes, version: 1.0.0 }\n")
	const head, web = "up1x: 1\nproject: { name: shop }\n", "services: { web: { backend: process, command: [sleep, \"3600\"] } }\n"
	w.write("up1x.yaml", head)
	w.must("apply")
	const changed = "  ~ service/web\n      command: [\"sleep\",\"3600\"] -> [\"sleep\",\"3601\"]\n"
	const back = "  ~ service/web\n      command: [\"sleep\",\"3601\"] -> [\"sleep\",\"3600\"]\n"
	for _, step := range []struct {
		name, file string
		project    string // what only a dry run prints, as no field of the Project itself changes
		says       string
	}{
		{"a new service", head + web, "  ~ project/shop\n", "  + service/web\n"},
		{"another command", head + strings.Replace(web, "3600", "3601", 1), "  ~ project/shop\n", changed},
		{
			"another command and a description", strings.Replace(head, "shop", "shop, description: Sells", 1) + web,
			"", "  ~ project/shop\n      description: (not set) -> \"Sells\"\n" + back,
		},
		{"no service", head, "", "  ~ project/shop\n      description: \"Sells\" -> (not set)\n  - service/web\n"},
		{
			"a policy", head + "policies: [{ name: closed, kind: Command, action: run, deny: closed }]\n",
			"", "  ~ project/shop\n      policies: (not set) -> [{\"action\":\"run\",\"deny\":\"closed\",\"kind\":\"Command\",\"name\":\"closed\"}]\n",
		},
		{"a package", head + "packages: [./pkgs/notes]\n", "", "      packages: (not set) -> [\"./pkgs/notes\"]\n"},
	} {
		w.write("up1x.yaml", step.file)
		for _, args := range [][]string{{"apply", "--dry-run"}, {"apply"}} {
			r := w.must(args...)
			dry := len(args) > 1
			got := regexp.MustCompile(` +runs .*`).ReplaceAllString(r.stdout, "")
			if !strings.Contains(got, step.says) || strings.Contains(got, "services") ||
				step.project != "" && strings.Contains(got, step.project) != dry {
				t.Errorf("%s: %v printed\n%s\nwant\n%s%s", step.name, args, r.stdout, step.project, step.says)
			}
		}
	}
}
