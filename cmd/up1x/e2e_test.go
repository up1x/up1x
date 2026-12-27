package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/storeloc"
)

// The tests here build the up1x program and the plugins of the exec, http,
// events, flow and runtime Packages, and run them as a user would, on a copy of an example.

// What the up1x program of the tests is built as, as that of a release is.
const (
	builtVersion = "0.1.0-alpha.1"
	builtCommit  = "0123456789abcdef0123456789abcdef01234567"
)

// built holds the programs the tests build once.
var built struct {
	up1x, exec, http, events, flow, runtime string
	err                                     error
}

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "up1x-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	built.up1x = filepath.Join(dir, "up1x")
	built.exec = filepath.Join(dir, "up1x-exec")
	built.http = filepath.Join(dir, "up1x-http")
	built.events = filepath.Join(dir, "up1x-events")
	built.flow = filepath.Join(dir, "up1x-flow")
	built.runtime = filepath.Join(dir, "up1x-runtime")
	for _, b := range []struct{ dir, out, pkg string }{
		{root, built.up1x, "./cmd/up1x"},
		{filepath.Join(root, "plugins", "exec"), built.exec, "."},
		{filepath.Join(root, "plugins", "http"), built.http, "."},
		{filepath.Join(root, "plugins", "events"), built.events, "."},
		{filepath.Join(root, "plugins", "flow"), built.flow, "."},
		{filepath.Join(root, "plugins", "runtime"), built.runtime, "."},
	} {
		// The kernel of these tests keeps the key of its store in a file,
		// never in the keyring of the system.
		cmd := exec.CommandContext(context.Background(), "go", "build", "-tags", "nokeyring",
			"-ldflags", "-X main.version="+builtVersion+" -X main.commit="+builtCommit, "-o", b.out, b.pkg)
		cmd.Dir = b.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintln(os.Stderr, string(out), err)
			return 1
		}
	}
	return m.Run()
}

// watchModules makes the results of the tests depend on the files of the
// modules whose programs they build, which Go does not see. Go notes the
// folders it reads only while tests run, so TestMain is too early for it.
// kernel/secret has a file that only the tag nokeyring builds.
var watchModules = sync.OnceValue(func() error {
	for _, module := range []string{"plugins", "sdk", "kernel/secret"} {
		if err := filepath.WalkDir(filepath.Join("..", "..", module), func(_ string, _ fs.DirEntry, err error) error { return err }); err != nil {
			return err
		}
	}
	return nil
})

// world is a home folder with a copy of the parts of the working copy the
// example needs, and the environment of its commands.
type world struct {
	t    *testing.T
	repo string // the copy of the working copy
	ws   string // examples/hello in it
	env  []string
	cfg  string // config.yaml
}

// newWorld is newWorldOf the hello example.
func newWorld(t *testing.T) *world {
	t.Helper()
	return newWorldOf(t, "hello")
}

// released is an official Package of a release in a list of packages.
var released = regexp.MustCompile(`\b(exec|http|events|flow|runtime)@\^[0-9][-.0-9a-z]*`)

// fromTheWorkingCopy returns the entry file content with the official Packages of the
// working copy in place of those of a release, which a test cannot fetch.
func fromTheWorkingCopy(content string) string {
	return released.ReplaceAllString(content, "../../plugins/$1")
}

// newWorldOf makes a world whose workspace is a copy of the example named
// example, with the official Packages of the working copy.
func newWorldOf(t *testing.T, example string) *world {
	t.Helper()
	if err := watchModules(); err != nil {
		t.Fatal(err)
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	src, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, repo: filepath.Join(home, "up1x")}
	w.ws = filepath.Join(w.repo, "examples", example)
	copyTree(t, filepath.Join(src, "examples", example), w.ws)
	copyTree(t, filepath.Join(src, "plugins", "exec", "defs"), filepath.Join(w.repo, "plugins", "exec", "defs"))
	copyTree(t, filepath.Join(src, "plugins", "exec", "objects"), filepath.Join(w.repo, "plugins", "exec", "objects"))
	copyFile(t, filepath.Join(src, "plugins", "exec", "up1x-package.yaml"), filepath.Join(w.repo, "plugins", "exec", "up1x-package.yaml"), 0o600)
	copyTree(t, filepath.Join(src, "plugins", "http", "defs"), filepath.Join(w.repo, "plugins", "http", "defs"))
	copyFile(t, filepath.Join(src, "plugins", "http", "up1x-package.yaml"), filepath.Join(w.repo, "plugins", "http", "up1x-package.yaml"), 0o600)
	copyTree(t, filepath.Join(src, "plugins", "events", "defs"), filepath.Join(w.repo, "plugins", "events", "defs"))
	copyFile(t, filepath.Join(src, "plugins", "events", "up1x-package.yaml"), filepath.Join(w.repo, "plugins", "events", "up1x-package.yaml"), 0o600)
	copyTree(t, filepath.Join(src, "plugins", "flow", "defs"), filepath.Join(w.repo, "plugins", "flow", "defs"))
	copyFile(t, filepath.Join(src, "plugins", "flow", "up1x-package.yaml"), filepath.Join(w.repo, "plugins", "flow", "up1x-package.yaml"), 0o600)
	copyTree(t, filepath.Join(src, "plugins", "runtime", "defs"), filepath.Join(w.repo, "plugins", "runtime", "defs"))
	copyFile(t, filepath.Join(src, "plugins", "runtime", "up1x-package.yaml"), filepath.Join(w.repo, "plugins", "runtime", "up1x-package.yaml"), 0o600)
	// Other users may execute the plugins, as programs that go build makes,
	// though their folders are closed to them.
	copyFile(t, built.exec, filepath.Join(w.repo, "plugins", "exec", "bin", "up1x-exec"), 0o755)
	copyFile(t, built.http, filepath.Join(w.repo, "plugins", "http", "bin", "up1x-http"), 0o755)
	copyFile(t, built.events, filepath.Join(w.repo, "plugins", "events", "bin", "up1x-events"), 0o755)
	copyFile(t, built.flow, filepath.Join(w.repo, "plugins", "flow", "bin", "up1x-flow"), 0o755)
	copyFile(t, built.runtime, filepath.Join(w.repo, "plugins", "runtime", "bin", "up1x-runtime"), 0o755)
	// Local Packages outside the workspace are found within its git
	// repository, as in the working copy.
	if out, err := exec.CommandContext(t.Context(), "git", "init", "-q", w.repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	// The socket path stays short.
	run, err := os.MkdirTemp("/tmp", "e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	w.cfg = filepath.Join(home, ".up1x", "config.yaml")
	w.env = []string{
		"HOME=" + home, "UP1X_HOME=", "USER=" + os.Getenv("USER"), "LOGNAME=" + os.Getenv("USER"),
		"PATH=" + os.Getenv("PATH"), "SHELL=/bin/sh", "LANG=C",
		"XDG_RUNTIME_DIR=" + run, "TMPDIR=" + os.TempDir(),
	}
	w.config("dev: { officialSources: [" + w.repo + "] }\n")
	w.write("up1x.yaml", fromTheWorkingCopy(w.entry()))
	t.Cleanup(w.stopKernel)
	return w
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".up1x" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		copyFile(t, p, filepath.Join(to, rel), 0o600)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func copyFile(t *testing.T, from, to string, mode os.FileMode) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, mode); err != nil {
		t.Fatal(err)
	}
}

func (w *world) config(content string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(w.cfg), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(w.cfg, []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// write writes a file of the workspace.
func (w *world) write(name, content string) {
	w.t.Helper()
	p := filepath.Join(w.ws, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) entry() string {
	name := "up1x.yaml"
	w.t.Helper()
	data, err := os.ReadFile(filepath.Join(w.ws, name))
	if err != nil {
		w.t.Fatal(err)
	}
	return string(data)
}

type result struct {
	code           int
	stdout, stderr string
}

// up1x runs the up1x program in the workspace, without a terminal, with
// extra added to its environment.
func (w *world) up1x(extra []string, args ...string) result {
	w.t.Helper()
	return w.up1xWithStdin(extra, "", args...)
}

// up1xWithStdin runs up1x with stdin as its standard input.
func (w *world) up1xWithStdin(extra []string, stdin string, args ...string) result {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, built.up1x, args...)
	cmd.Dir = w.ws
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(append([]string{}, w.env...), extra...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	code := 0
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code = ee.ExitCode()
	} else if err != nil {
		w.t.Fatal(err)
	}
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
}

func (w *world) must(args ...string) result {
	w.t.Helper()
	r := w.up1x(nil, args...)
	if r.code != 0 {
		w.t.Fatalf("up1x %s = %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r
}

// object returns the object at ref, as up1x get -o json prints it.
func (w *world) object(ref string) map[string]any {
	w.t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(w.must("get", ref, "-o", "json").stdout), &m); err != nil {
		w.t.Fatal(err)
	}
	return m
}

// failure returns the reason of the error of run, or "".
func failure(run map[string]any) string {
	e, _ := run["status"].(map[string]any)["error"].(map[string]any)
	s, _ := e["reason"].(string)
	return s
}

// runs returns how many Runs the store holds.
func (w *world) runs() int {
	w.t.Helper()
	var list struct{ Items []any }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
		w.t.Fatal(err)
	}
	return len(list.Items)
}

// location returns where the store of the workspace is, once a command has
// made it: a store made here would go to the state folder of the user who
// runs the tests, as this process does not have the environment of w.
func (w *world) location() (*storeloc.Location, error) {
	if _, err := os.Stat(filepath.Join(w.ws, storeloc.MetaFolder, storeloc.StorePathFile)); err != nil {
		return nil, err
	}
	return storeloc.Find(w.ws)
}

// stopKernel stops the kernel of the workspace, if one runs.
func (w *world) stopKernel() {
	loc, err := w.location()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := daemon.Dial(ctx, loc)
	if err != nil {
		return
	}
	_ = c.Call(ctx, daemon.MethodShutdown, nil, nil)
	_ = c.Close()
	for {
		if _, ok, _ := daemon.ReadInfo(loc.Dir); !ok {
			return
		}
		if ctx.Err() != nil {
			w.t.Error("the kernel does not stop")
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// started is a world whose workspace is trusted and applied.
func started(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.must("trust")
	w.must("apply")
	return w
}

func TestTheFoundation(t *testing.T) {
	t.Parallel()
	w := newWorld(t)

	// 1. Without a terminal, an untrusted workspace is not applied.
	if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr, "up1x trust") {
		t.Fatalf("apply before trust = %d %q, want a failure naming up1x trust", r.code, r.stderr)
	}

	// 2. trust, then apply: the kernel starts, host/local is made, and its
	// converge probe succeeds without an Input.
	if r := w.must("trust"); !strings.Contains(r.stdout, "exec") {
		t.Errorf("trust printed %q, want the table with the exec Package", r.stdout)
	}
	if r := w.must("apply"); !strings.Contains(r.stdout, "Succeeded") {
		t.Errorf("apply printed %q, want the converge Succeeded", r.stdout)
	}
	// The install makes one Run, the probe of host/local; the Command makes
	// none.
	if n := w.runs(); n != 1 {
		t.Errorf("Runs after the first apply = %d, want only the probe", n)
	}
	host := w.object("host/local")
	outputs, _ := host["status"].(map[string]any)["outputs"].(map[string]any)
	for _, k := range []string{"os", "arch", "hostname", "user"} {
		if s, _ := outputs[k].(string); s == "" {
			t.Errorf("outputs of host/local = %v, want %s", outputs, k)
		}
	}

	// 3. The command runs without approval, and its log shows its output.
	r := w.must("run", "command/hello")
	name := runName(t, r.stderr)
	if logs := w.must("logs", name); !strings.Contains(logs.stdout, "hello from up1x") {
		t.Errorf("logs = %q, want the output of the command", logs.stdout)
	}

	// 4. An apply without changes makes no Run.
	before := w.runs()
	w.must("apply")
	if after := w.runs(); after != before {
		t.Errorf("Runs after an apply without changes = %d, want %d", after, before)
	}
}

// runLog runs the default action of ref and returns the log of its Run.
func (w *world) runLog(ref string) string {
	w.t.Helper()
	return w.must("logs", runName(w.t, w.must("run", ref).stderr)).stdout
}

// runName returns the name of the Run that a command printed, as the last word of
// it that is run/ with an id, or the first that is an id.
func runName(t *testing.T, out string) string {
	t.Helper()
	if _, id, ok := strings.CutLast(out, "run/…"); ok {
		return id[:8]
	}
	for f := range strings.FieldsSeq(out) {
		f = strings.TrimPrefix(strings.Trim(f, ".,:()"), "run/")
		if len(f) >= 8 && strings.Trim(f, "0123456789abcdef-…") == "" {
			return strings.TrimPrefix(f, "…")
		}
	}
	t.Fatalf("no Run name in %q", out)
	return ""
}

// awaited returns the name of the Run that r, of up1x run, says awaits an approval.
func awaited(t *testing.T, r result) string {
	t.Helper()
	_, after, ok := strings.Cut(r.stderr, "up1x approve ")
	if !ok || r.code != 4 {
		t.Fatalf("run = %d %q %q, want 4 and what approves it", r.code, r.stdout, r.stderr)
	}
	return strings.Fields(after)[0]
}

func TestInputsReachTheCommandWithTheirDefaults(t *testing.T) {
	t.Parallel()
	w := started(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "    argv: [echo, hello from up1x]\n",
		"    argv: [sh, -c, 'echo \"hello $UP1X_INPUT_WHO from $UP1X_INPUT_PLACE\"']\n"+
			"    inputs:\n      type: object\n      properties:\n"+
			"        who: { type: string }\n        place: { type: string, default: up1x }\n", 1))
	w.must("apply")
	name := runName(t, w.must("run", "command/hello", "--with", "who=world").stderr)
	if logs := w.must("logs", name).stdout; !strings.Contains(logs, "hello world from up1x") {
		t.Errorf("logs = %q, want the input given with --with and the default of the other", logs)
	} // An input the command does not declare is refused before any Run.
	before := w.runs()
	if r := w.up1x(nil, "run", "command/hello", "--with", "nope=1"); r.code != 2 {
		t.Errorf("run --with nope=1 = %d %q, want 2", r.code, r.stderr)
	}
	if after := w.runs(); after != before {
		t.Errorf("Runs after a refused input = %d, want %d", after, before)
	}
}

func TestTheOutputOfAnEphemeralCommandIsPrintedAndNeverStored(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	// The words that it prints are nowhere in the workspace.
	w.write("up1x.yaml", strings.Replace(w.entry(), "    argv: [echo, hello from up1x]\n",
		"    argv: [sh, -c, 'echo \"printed $((40+2)) times\"; echo \"warned $((40+2)) times\" >&2']\n    logs: ephemeral\n", 1))
	w.must("trust")
	w.must("apply")
	r := w.must("run", "command/hello")
	if !strings.Contains(r.stdout, "printed 42 times\n") || !strings.Contains(r.stderr, "warned 42 times\n") {
		t.Errorf("run printed %q and %q, want what the command wrote", r.stdout, r.stderr)
	}
	loc, err := w.location()
	if err != nil {
		t.Fatal(err)
	}
	w.stopKernel()
	err = filepath.WalkDir(loc.Dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			var b []byte
			if b, err = os.ReadFile(p); bytes.Contains(b, []byte("42 times")) {
				t.Errorf("%s holds what the command wrote", p)
			}
		}
		if errors.Is(err, fs.ErrNotExist) {
			// The kernel that stops removes some of its files.
			return nil
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// Whoever asks the next kernel is told, rather than shown nothing.
	if r := w.must("logs", runName(t, r.stderr[strings.LastIndex(strings.TrimSpace(r.stderr), "\n")+1:])); r.stdout != "" || !strings.Contains(r.stderr, "no longer held") {
		t.Errorf("logs after a restart = %q and %q, want a note that they are no longer held", r.stdout, r.stderr)
	}
}

func TestARunWithoutAllowAwaitsApproval(t *testing.T) {
	t.Parallel()
	w := started(t)
	r := w.up1x(nil, "run", "host/local", "--", "true")
	if r.code != 4 || !strings.Contains(r.stderr, "up1x approve") {
		t.Fatalf("run host/local -- true = %d %q, want 4 and the approve command", r.code, r.stderr)
	}
	name := awaited(t, r)
	if a := w.up1x(nil, "approve", name); a.code != 0 {
		t.Errorf("approve = %d %s %s", a.code, a.stdout, a.stderr)
	}
}

func TestAnAllowThatNamesTheBuiltInHostFreesItsCommands(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", w.entry()+"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: this-machine }\n"+
		"spec: { match: { names: [host/local], actions: [exec] }, decision: allow }\n")
	w.must("trust")
	w.must("apply")
	if r := w.must("run", "host/local", "--", "true"); !strings.Contains(r.stderr, "Succeeded") {
		t.Errorf("run printed %q, want it to succeed without an approval", r.stderr)
	}
}

func TestChangingTheEnvOfACommandMakesItsWaitingRunStale(t *testing.T) {
	t.Parallel()
	w := started(t)
	entry := w.entry()
	command := func(value string) string {
		return entry + "  deploy: { argv: [sh, -c, 'echo \"$TARGET\"'], env: { TARGET: " + value + " } }\n"
	}
	w.write("up1x.yaml", command("staging"))
	w.must("apply")
	r := w.up1x([]string{"UP1X_AGENT=1"}, "run", "command/deploy")
	if r.code != 4 || !strings.Contains(r.stderr, "up1x approve") {
		t.Fatalf("run command/deploy = %d %q, want it to wait for approval", r.code, r.stderr)
	}
	name := awaited(t, r)
	// The approval is asked for the env it was judged with.
	w.write("up1x.yaml", command("production"))
	w.must("apply")
	if a := w.up1x(nil, "approve", name); a.code == 0 {
		t.Errorf("approve after env changed = 0 %q, want a refusal", a.stdout)
	}
	status, _ := w.object("run/" + name)["status"].(map[string]any)
	reason, _ := status["error"].(map[string]any)["reason"].(string)
	if status["phase"] != "Stale" || reason != "DigestChanged" {
		t.Errorf("run after env changed: phase %v, reason %q, want Stale and DigestChanged", status["phase"], reason)
	}
	if log := w.must("logs", name).stdout; strings.Contains(log, "production") || strings.Contains(log, "staging") {
		t.Errorf("the Run ran: %q", log)
	}
}

func TestAnOfficialSourceNeedsDevelopmentMode(t *testing.T) {
	t.Parallel()
	w := started(t)
	w.config("")
	r := w.up1x(nil, "apply", "--locked")
	if r.code == 0 || !strings.Contains(r.stderr, "dev.officialSources") {
		t.Errorf("apply --locked without dev.officialSources = %d %q, want a failure naming it", r.code, r.stderr)
	}
}

// notes is a local Package with a data kind.
var notes = map[string]string{
	"pkgs/notes/up1x-package.yaml": "package: { name: notes, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
	"pkgs/notes/defs/note.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: notes.notes.example.com }\nspec:\n" +
		"  group: notes.example.com\n  names: { kind: Note, plural: notes, singular: note }\n  owner: { data: true }\n" +
		"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
		"      schema:\n        spec: { type: object, properties: { text: { type: string } } }\n",
}

func TestTrust(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	agent := []string{"UP1X_AGENT=1"}
	trustFile := filepath.Join(filepath.Dir(w.cfg), "trust.yaml")

	if r := w.up1x(agent, "trust"); r.code != 3 {
		t.Errorf("trust by an agent = %d %q, want 3", r.code, r.stderr)
	}
	if _, err := os.Stat(trustFile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("trust by an agent wrote %s: %v", trustFile, err)
	}
	// Without a terminal, trust records the trust and prints the table.
	if r := w.must("trust"); !strings.Contains(r.stdout, "exec") {
		t.Errorf("trust printed %q, want the table", r.stdout)
	}
	w.must("apply")

	// A new Package needs the owner, never an agent.
	for name, content := range notes {
		w.write(name, content)
	}
	entry := w.entry()
	w.write("up1x.yaml", strings.Replace(entry, "packages: [../../plugins/exec]", "packages: [../../plugins/exec, ./pkgs/notes]", 1))
	if r := w.up1x(agent, "apply"); r.code == 0 || !strings.Contains(r.stderr, "up1x trust") {
		t.Errorf("apply of a new Package by an agent = %d %q, want a failure naming up1x trust", r.code, r.stderr)
	}
	w.must("trust")
	w.must("apply")

	// Another order of the same Packages needs no trust again.
	w.write("up1x.yaml", strings.Replace(entry, "packages: [../../plugins/exec]", "packages: [./pkgs/notes, ../../plugins/exec]", 1))
	w.must("apply")
}

func TestADataObjectMakesNoRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for name, content := range notes {
		w.write(name, content)
	}
	w.write("up1x.yaml", strings.Replace(w.entry(), "packages: [../../plugins/exec]", "packages: [../../plugins/exec, ./pkgs/notes]", 1))
	w.must("trust")
	w.must("apply")
	before := w.runs()
	w.write("up1x.yaml", w.entry()+"---\napiVersion: notes.example.com/v1\nkind: Note\nmetadata: { name: todo }\nspec: { text: buy milk }\n")
	w.must("apply")
	if after := w.runs(); after != before {
		t.Errorf("Runs after applying a data object = %d, want %d", after, before)
	}
	note := w.object("note/todo")
	if text := note["spec"].(map[string]any)["text"]; text != "buy milk" {
		t.Errorf("spec of note/todo = %v, want its text", note["spec"])
	}
}

func TestLayers(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.prod.yaml", "apiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: prod }\n"+
		"spec:\n  target: { kind: Command, name: hello }\n  patch: { spec: { argv: [echo, hello from prod] } }\n")
	w.must("trust")
	// A new store with a layer file needs a choice.
	if r := w.up1x(nil, "apply"); r.code == 0 || !strings.Contains(r.stderr, "--layer") {
		t.Fatalf("apply without a layer = %d %q, want a refusal naming --layer", r.code, r.stderr)
	}
	w.must("apply", "--no-layer")
	if out := w.runLog("command/hello"); strings.Contains(out, "prod") {
		t.Errorf("without the layer the command printed %q", out)
	}
	w.must("apply", "--layer", "prod")
	// The active layer stays.
	w.must("apply")
	if out := w.runLog("command/hello"); !strings.Contains(out, "hello from prod") {
		t.Errorf("with the layer the command printed %q, want hello from prod", out)
	}
	// Two layers at once are a usage error.
	if r := w.up1x(nil, "apply", "--layer", "a", "--layer", "b"); r.code != 2 {
		t.Errorf("apply --layer a --layer b = %d, want 2", r.code)
	}
}

func TestPruningAReferredHostIsAConflict(t *testing.T) {
	t.Parallel()
	w := started(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "project: { name: hello }", "project: { name: hello, profile: serve }", 1))
	// It brings no host/local, so the user is asked about the Packages again.
	if r := w.up1x(nil, "apply"); r.code != 2 || strings.Contains(r.stderr, "ObjectInUse") || !strings.Contains(r.stderr, "security profile") {
		t.Errorf("apply with another profile = %d %q, want a question first", r.code, r.stderr)
	}
	w.must("trust")
	r := w.up1x(nil, "apply")
	if r.code != 2 || !strings.Contains(r.stderr, "ObjectInUse") || !strings.Contains(r.stderr, "kind: Command") || !strings.Contains(r.stderr, "name: hello") {
		t.Errorf("apply that prunes host/local = %d %q, want a Conflict naming the Command", r.code, r.stderr)
	}
}

func TestASecretValueIsSetButNeverShown(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", w.entry()+"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: x }\nspec: { keys: [value, other] }\n")
	w.must("trust")
	w.must("apply")
	const plain = "e2e-secret-value"
	r := w.up1xWithStdin(nil, plain+"\n", "secret", "set", "x")
	if r.code != 0 || !strings.Contains(r.stdout, "secret/x key value set") {
		t.Fatalf("secret set x = %d %q %q", r.code, r.stdout, r.stderr)
	}
	if out := w.must("get", "secrets").stdout; !strings.Contains(out, "KEYS") || !strings.Contains(out, "value,other") {
		t.Errorf("get secrets printed %q, want the names of the keys", out)
	}
	for _, args := range [][]string{{"get", "secrets"}, {"get", "secret/x"}, {"get", "secret/x", "-o", "json"}, {"get", "secret/x", "-o", "yaml"}, {"get", "secret/x", "--rendered"}} {
		if out := w.must(args...).stdout; strings.Contains(out, plain) {
			t.Errorf("up1x %s prints the value: %s", strings.Join(args, " "), out)
		}
	}
	if r := w.up1x(nil, "doctor"); !strings.Contains(r.stdout, "the key of the store is in the file") {
		t.Errorf("doctor = %q, want a warning of the key file", r.stdout)
	}
}

// firstChangeable returns the first folder from / on the real path of dir
// that the user owns or may write.
func firstChangeable(t *testing.T, dir string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	var above []string
	for d := dir; ; d = filepath.Dir(d) {
		above = append(above, d)
		if d == filepath.Dir(d) {
			break
		}
	}
	for _, d := range slices.Backward(above) {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatal(err)
		}
		if int(info.Sys().(*syscall.Stat_t).Uid) == os.Getuid() || syscall.Access(d, 2 /* W_OK */) == nil {
			return d
		}
	}
	t.Fatalf("the user can change no folder of %s", dir)
	return ""
}

func TestDoctorSuggestsRulesForCommandsWithFixedArguments(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root needs no rules")
	}
	w := newWorld(t)
	// The login shell of the user puts a folder of theirs into PATH.
	home := filepath.Dir(w.repo)
	copyFile(t, built.exec, filepath.Join(home, "bin", "up1x-my-tool"), 0o700)
	if err := os.WriteFile(filepath.Join(home, ".profile"), []byte("PATH=/usr/bin:/bin:$HOME/bin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := func(name, spec string) string {
		return "\n  " + name + ": { " + spec + ", privileged: true }"
	}
	w.write("up1x.yaml", strings.TrimRight(w.entry(), "\n")+
		command("update", "argv: [ls, /etc]")+
		command("bare", "argv: [ls]")+
		command("mine", "argv: [up1x-my-tool, x]")+
		command("scripted", "script: id, interpreter: [sh]")+
		command("asks", "argv: [ls, /etc], inputs: { type: object, properties: { dir: { type: string } } }")+
		command("env", "argv: [ls, /etc], env: { TOKEN: e2e-env-value }")+"\n")
	w.must("trust")
	w.must("apply")

	ls := "/usr/bin/ls"
	if _, err := os.Stat(ls); err != nil {
		ls = "/bin/ls"
	}
	out := w.must("doctor", "--sudoers").stdout
	var rules []string
	for line := range strings.Lines(out) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			_, rule, _ := strings.Cut(line, " ")
			rules = append(rules, rule)
		}
	}
	want := []string{`ALL=(root) NOPASSWD: ` + ls + ` ""`, "ALL=(root) NOPASSWD: " + ls + " /etc"}
	if strings.Join(rules, "\n") != strings.Join(want, "\n") {
		t.Errorf("rules = %q, want %q; all it printed:\n%s", rules, want, out)
	}
	// The actions without a rule, each with why, come last.
	_, rest, _ := strings.Cut(out, "\n# These need the password:\n")
	for _, reason := range []string{
		"# host/local exec-root: its program and arguments come from each Run\n",
		"# command/mine run: up1x-my-tool is in the PATH of the user only where the user can change what would run as root: ",
		"# command/scripted run: it runs a script, which sudo does not see\n",
		"# command/asks run: its inputs reach the program as environment variables",
		"# command/env run: its env passes variables",
	} {
		if !strings.Contains(rest, reason) {
			t.Errorf("doctor --sudoers lacks %q among the actions that need the password:\n%s", reason, out)
		}
	}
	// What the user can change is a folder that holds the program: the
	// first from /, as the folders come before the program itself. Those
	// of the temporary folder of the test may come before bin.
	_, changed, _ := strings.Cut(rest, "# command/mine run: ")
	_, changed, _ = strings.Cut(changed, "(the user can change ")
	changed, _, _ = strings.Cut(changed, ",")
	if want := firstChangeable(t, filepath.Join(home, "bin")); changed != want {
		t.Errorf("command/mine: the user can change %q, want %s", changed, want)
	}
	// The Commands raise their privileges at host/local, which local in
	// sudo.nopasswd names too.
	if !strings.Contains(out, "lists local;") || strings.Contains(out, "host/local;") || strings.Contains(out, "host/local and") {
		t.Errorf("doctor --sudoers names this machine other than once as local for sudo.nopasswd:\n%s", out)
	}
	w.stopKernel()
	w.config("dev: { officialSources: [" + w.repo + "] }\nsudo: { nopasswd: [local] }\n")
	if out := w.must("doctor", "--sudoers").stdout; strings.Contains(out, "sudo.nopasswd") {
		t.Errorf("with sudo.nopasswd [local], doctor --sudoers still asks for host/local:\n%s", out)
	}
	w.stopKernel()
	w.config("dev: { officialSources: [" + w.repo + "] }\n")
	// hello runs with privilege user.
	if strings.Contains(out, "command/hello") || strings.Contains(out, "e2e-env-value") || strings.Contains(out, "SETENV") {
		t.Errorf("doctor --sudoers prints what it must not:\n%s", out)
	}

	// Variables that env.allow passes reach every program, which no rule
	// without a password takes.
	w.stopKernel()
	w.config("dev: { officialSources: [" + w.repo + "] }\nenv: { allow: [E2E_TOKEN] }\n")
	w.env = append(w.env, "E2E_TOKEN=e2e-env-value")
	out = w.must("doctor", "--sudoers").stdout
	if strings.Contains(out, "NOPASSWD") || !strings.Contains(out, "# command/update run: env.allow in the user configuration passes E2E_TOKEN") || strings.Contains(out, "e2e-env-value") {
		t.Errorf("with env.allow, doctor --sudoers printed:\n%s", out)
	}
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
	loc, err := w.location()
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

func TestAMissingToolIsWarnedOfByTrustAndDoctor(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	pkg := filepath.Join(w.repo, "plugins", "exec", "up1x-package.yaml")
	data, err := os.ReadFile(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pkg, append(data, "tools: [up1x-no-such-tool]\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	const warning = "tool up1x-no-such-tool is not on PATH"
	if out := w.must("trust").stdout; !strings.Contains(out, warning) {
		t.Errorf("trust = %q, want %q", out, warning)
	}
	// The converge of host/local fails before the plugin runs it.
	if r := w.up1x(nil, "apply"); !strings.Contains(r.stdout+r.stderr, "ToolMissing") {
		t.Errorf("apply = %d %q %q, want ToolMissing", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x(nil, "doctor"); r.code != 1 || !strings.Contains(r.stdout, "warning: Package exec: "+warning) {
		t.Errorf("doctor = %d %q, want a warning of the tool", r.code, r.stdout)
	}
}
