package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/yamlval"
)

func TestExpandWritesTheFilesInFullAndAppliesToTheSame(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "    argv: [echo, hello from up1x]\n",
		"    argv: [echo, \"on\", \"0x1F\", \"${project.name}\"]\n    env: { \"on\": \"yes\" }\n    metadata: { labels: { team: web } }\n", 1)+"policies: [{ name: ask, kind: Command, action: run, deny: closed today }]\n")
	w.must("apply")
	before := tree(t, w.repo)
	out := w.must("expand").stdout
	if diff := cmp.Diff(before, tree(t, w.repo)); diff != "" {
		t.Errorf("expand changed files (-before +after):\n%s", diff)
	}
	docs, err := yamlval.Parse("up1x.yaml", []byte(out))
	if err != nil {
		t.Fatalf("expand printed\n%s\nwhich does not read back: %v", out, err)
	}
	found := map[any]map[string]any{}
	for _, d := range docs {
		found[d.Value["kind"]] = d.Value
	}
	if len(docs) != 3 || found["Project"] == nil {
		t.Fatalf("expand printed\n%s\nwant a Project, a Command and a Policy", out)
	}
	if diff := cmp.Diff(map[string]any{
		"apiVersion": "exec.up1x.dev/v1alpha1", "kind": "Command",
		"metadata": map[string]any{"name": "hello", "labels": map[string]any{"team": "web"}},
		"spec": map[string]any{
			"argv": []any{"echo", "on", "0x1F", "${project.name}"}, "env": map[string]any{"on": "yes"},
		},
	}, found["Command"]); diff != "" {
		t.Errorf("the Command (-want +got):\n%s", diff)
	}
	match, _ := found["Policy"]["spec"].(map[string]any)["match"].(map[string]any)
	if diff := cmp.Diff([]any{"exec.up1x.dev/Command"}, match["kinds"]); diff != "" {
		t.Errorf("the kinds of the Policy (-want +got):\n%s", diff)
	}

	// -f names another file, though the kernel runs with the entry file.
	w.write("other.yaml", strings.Replace(w.entry(), "  hello:", "  other:", 1))
	if o := w.must("expand", "-f", "other.yaml").stdout; !strings.Contains(o, "name: other\n") {
		t.Errorf("expand -f other.yaml printed\n%s\nwant the Command other", o)
	}

	command := w.object("command/hello")
	w.write("up1x.yaml", out)
	w.must("apply", "--locked")
	if diff := cmp.Diff(command, w.object("command/hello")); diff != "" {
		t.Errorf("the Command after applying what expand printed (-before +after):\n%s", diff)
	}
	if r := w.up1x(nil, "run", "command/hello"); r.code != 3 || !strings.Contains(r.stderr, "closed today") {
		t.Errorf("run under the expanded Policy = %d %q %q, want it denied", r.code, r.stdout, r.stderr)
	}
}

func TestGetRenderedShowsTheEffectiveSpec(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "hello from up1x]", "\"I am ${project.name} \\e[31m\"]\n    timeout: 90s", 1))
	w.must("apply")
	out := w.must("get", "command/hello", "--rendered").stdout
	for _, want := range []string{"I am hello ", "timeoutMs: 90000", "reversibility: irreversible", "host: host/local"} {
		if !strings.Contains(out, want) {
			t.Errorf("get --rendered printed\n%s\nwant %q", out, want)
		}
	}
	if strings.Contains(out, "${") || strings.Contains(out, "\x1b") {
		t.Errorf("get --rendered printed\n%q\nwant no template and no escape sequence", out)
	}
	var r struct{ Spec map[string]any }
	if err := json.Unmarshal([]byte(w.must("get", "command/hello", "--rendered", "-o", "json").stdout), &r); err != nil || r.Spec["timeout"] != "90s" {
		t.Errorf("get --rendered -o json gives %v, %v", r.Spec, err)
	}
	for _, args := range [][]string{{"get", "commands", "--rendered"}, {"get", "command/hello", "--rendered", "-w"}, {"get", "command/nope", "--rendered"}, {"get", "command/nope", "-w"}, {"get", "command/", "-w"}, {"expand", "x"}} {
		if r := w.up1x(nil, args...); r.code != 2 {
			t.Errorf("up1x %s = %d %q, want 2", strings.Join(args, " "), r.code, r.stderr)
		}
	}
}

func TestCheckTellsWhatToLookAtAndFailsOnAnError(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.must("apply")
	if r := w.must("check"); r.stdout != "✓ no errors\n" {
		t.Errorf("check of the example printed\n%s\nwant that there are no errors", r.stdout)
	}
	if r := w.must("check", "-o", "json"); r.stdout != "{\"findings\":[]}\n" {
		t.Errorf("check -o json of the example = %q, want no findings", r.stdout)
	}

	hello := w.entry()
	w.write("up1x.yaml", strings.Replace(hello, "argv: [echo, hello from up1x]", "argv: [cat, ~/.ssh/config]", 1))
	before, stored := tree(t, w.repo), w.object("command/hello")
	r := w.up1x([]string{"UP1X_AGENT=1"}, "check")
	if out := unwrapped(r.stdout); r.code != 0 || !strings.HasPrefix(out, "! up1x.yaml:") || !strings.Contains(out, "  command/hello names .ssh") || !strings.Contains(out, " (SecretInLog) set logs: ephemeral\n\n✓ no errors, 1 warning\n") {
		t.Errorf("check by an agent = %d %q %q, want 0 and a warning with its place and what to do", r.code, r.stdout, r.stderr)
	}
	if diff := cmp.Diff(before, tree(t, w.repo)); diff != "" {
		t.Errorf("check changed files (-before +after):\n%s", diff)
	}
	if diff := cmp.Diff(stored, w.object("command/hello")); diff != "" {
		t.Errorf("check changed the Command (-before +after):\n%s", diff)
	}

	w.write("up1x.yaml", strings.Replace(hello, "argv: [echo, hello from up1x]", "argv: 1", 1))
	for _, args := range [][]string{{"check"}, {"check", "-o", "json"}} {
		if r := w.up1x(nil, args...); r.code != 2 || !strings.Contains(r.stdout, "InvalidSpec") {
			t.Errorf("up1x %s = %d %q %q, want 2 and the error", strings.Join(args, " "), r.code, r.stdout, r.stderr)
		}
	}
	for _, args := range [][]string{{"check", "x"}, {"check", "--layer", "prod", "--no-layer"}} {
		if r := w.up1x(nil, args...); r.code != 2 || r.stdout != "" {
			t.Errorf("up1x %s = %d %q, want 2", strings.Join(args, " "), r.code, r.stdout)
		}
	}
}

// unwrapped returns text, what up1x check printed, with each finding in one line.
func unwrapped(text string) string { return wrapped.ReplaceAllString(text, " $1") }

var wrapped = regexp.MustCompile(`\n  (\S)`)

// watcher is up1x get -w while it runs.
type watcher struct {
	t     *testing.T
	cmd   *exec.Cmd
	lines chan string
}

func (w *world) watch(args ...string) *watcher {
	w.t.Helper()
	cmd := exec.CommandContext(w.t.Context(), built.up1x, append([]string{"get", "-w"}, args...)...)
	cmd.Dir, cmd.Env = w.ws, w.env
	out, err := cmd.StdoutPipe()
	if err != nil {
		w.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	x := &watcher{t: w.t, cmd: cmd, lines: make(chan string, 1000)}
	go func() {
		defer close(x.lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			x.lines <- sc.Text()
		}
	}()
	return x
}

// next returns the next line that the watch prints.
func (x *watcher) next() string {
	x.t.Helper()
	select {
	case l, ok := <-x.lines:
		if !ok {
			x.t.Fatal("get -w ended")
		}
		return l
	case <-time.After(30 * time.Second):
		x.t.Fatal("get -w printed nothing more")
		return ""
	}
}

// end returns the lines left and the exit code of the watch, once it ends.
func (x *watcher) end() (rest []string, code int) {
	x.t.Helper()
	limit := time.After(30 * time.Second)
	for {
		select {
		case l, ok := <-x.lines:
			if ok {
				rest = append(rest, l)
				continue
			}
			_ = x.cmd.Wait()
			return rest, x.cmd.ProcessState.ExitCode()
		case <-limit:
			x.t.Fatal("get -w does not end")
		}
	}
}

func (x *watcher) interrupt() {
	x.t.Helper()
	if err := x.cmd.Process.Signal(os.Interrupt); err != nil {
		x.t.Fatal(err)
	}
	if _, code := x.end(); code != 0 {
		x.t.Errorf("get -w after an interrupt = %d, want 0", code)
	}
}

func TestGetWatchFollowsAChangeFromAnotherTerminal(t *testing.T) {
	t.Parallel()
	w := started(t)
	entry := w.entry()
	all, named := w.watch("commands"), w.watch("command/hello")
	for _, x := range []*watcher{all, named} {
		if l := x.next(); !strings.HasPrefix(l, "EVENT") || !strings.Contains(l, "NAME") {
			t.Errorf("get -w printed %q first, want the head of a table", l)
		}
	}
	w.write("up1x.yaml", entry+"  second:\n    argv: [ls]\n")
	w.must("apply")
	if l := all.next(); !strings.HasPrefix(l, "ADDED ") || !strings.Contains(l, "second") {
		t.Errorf("get -w printed %q, want second ADDED", l)
	}
	w.write("up1x.yaml", strings.Replace(entry, "hello from up1x", "hello again", 1))
	w.must("apply")
	if l := named.next(); !strings.HasPrefix(l, "MODIFIED ") || !strings.Contains(l, "hello") {
		t.Errorf("get -w of one object printed %q, want hello MODIFIED", l)
	}
	seen := map[string]bool{}
	for !seen["MODIFIED hello"] || !seen["DELETED second"] {
		f := strings.Fields(all.next())
		seen[f[0]+" "+f[1]] = true
	}
	all.interrupt()
	named.interrupt()
}

func TestGetWatchPrintsEventsUntilTheKernelStops(t *testing.T) {
	t.Parallel()
	w := started(t)
	entry := w.entry()
	asJSON, asYAML := w.watch("command/hello", "-o", "json"), w.watch("command/hello", "-o", "yaml")
	// They print nothing before a change, so changes are made until both have
	// printed, and then one more, which both print before the kernel stops.
	change := func(i int) {
		w.write("up1x.yaml", strings.Replace(entry, "hello from up1x", "hello "+strings.Repeat("x", i), 1))
		w.must("apply")
	}
	i := 1
	for ; len(asJSON.lines) == 0 || len(asYAML.lines) == 0; i++ {
		if i > 30 {
			t.Fatal("get -w -o printed none of 30 changes")
		}
		change(i)
		time.Sleep(200 * time.Millisecond)
	}
	nJSON, nYAML := len(asJSON.lines), len(asYAML.lines)
	change(i)
	if !eventually(func() bool { return len(asJSON.lines) > nJSON && len(asYAML.lines) > nYAML }) {
		t.Fatal("get -w -o did not print the last change")
	}
	w.stopKernel()
	lines, code := asJSON.end()
	if code == 0 {
		t.Error("get -w -o json = 0 once the kernel stopped, want a failure")
	}
	if len(lines) < 3 || !strings.HasPrefix(lines[len(lines)-1], `{"error":`) {
		t.Fatalf("get -w -o json printed %q, want a line for each change and the error that ended it", lines)
	}
	lines = lines[:len(lines)-1]
	for _, l := range lines {
		var ev struct{ Type string }
		if err := json.Unmarshal([]byte(l), &ev); err != nil || ev.Type != "MODIFIED" {
			t.Errorf("get -w -o json printed %q, %v, want a MODIFIED", l, err)
		}
	}
	lines, code = asYAML.end()
	if code == 0 {
		t.Error("get -w -o yaml = 0 once the kernel stopped, want a failure")
	}
	docs, err := yamlval.Parse("events", []byte(strings.Join(lines, "\n")))
	if err != nil || len(docs) < 3 || docs[len(docs)-1].Value["error"] == nil {
		t.Fatalf("get -w -o yaml printed %d documents, %v:\n%s", len(docs), err, strings.Join(lines, "\n"))
	}
	for _, d := range docs[:len(docs)-1] {
		if d.Value["type"] != "MODIFIED" {
			t.Errorf("get -w -o yaml printed the event %v, want a MODIFIED", d.Value)
		}
	}
}
