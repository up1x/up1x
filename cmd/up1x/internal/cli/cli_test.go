package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/storeloc"
)

// testPlugin is the program of the test plugin, built once.
var testPlugin string

func TestMain(m *testing.M) {
	// The test binary is also the up1x program the CLI starts kernels with,
	// and the wrapper of their plugins.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case plugin.WrapperCommand:
			os.Exit(plugin.RunWrapper(os.Args[2:]))
		case "kernel":
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
			code := cli.Run(ctx, &cli.Env{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Version: "1.0.0", Keyring: secret.NoKeyring{}})
			stop()
			os.Exit(code)
		}
	}
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "up1x-cli-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// The test plugin lives in the sdk module, built from its folder.
	testPlugin = filepath.Join(dir, "testplugin")
	build := exec.CommandContext(context.Background(), "go", "build", "-o", testPlugin, "./internal/testplugin")
	build.Dir = filepath.Join("..", "..", "..", "..", "sdk")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintln(os.Stderr, string(out), err)
		return 1
	}
	return m.Run()
}

const inputs = "{ type: object, properties: { do: { type: string }, input: { type: object }, token: { type: string, x-up1x-sensitive: true }, file: { type: string }, wait: { type: string }, succeedAt: { type: integer } } }"

const argsInputs = "{ type: object, properties: { argv: { type: array, items: { type: string }, x-up1x-args: true } } }"

func files() map[string]string {
	traits := "traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user }"
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n" +
			"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: m1 }\nspec: { size: 1 }\n",
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Machine], actions: true } }\n" +
			"definitions: [\"defs/*.yaml\"]\n",
		"pkgs/machines/defs/machine.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: machines.machines.example.com }\nspec:\n" +
			"  group: machines.example.com\n  names: { kind: Machine, plural: machines, singular: machine, shortNames: [m] }\n" +
			"  owner: { plugin: machines }\n  defaultAction: run\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      columns: [{ name: Size, path: .spec.size }]\n" +
			"      schema:\n        spec: { type: object, properties: { size: { type: integer } } }\n        status: { type: object }\n" +
			"  lifecycle: { converge: apply, delete: remove }\n" +
			"  actions:\n" +
			"    - { name: apply, inputs: " + inputs + ", " + traits + " }\n" +
			"    - { name: remove, inputs: " + inputs + ", " + traits + " }\n" +
			"    - { name: run, inputs: " + inputs + ", " + traits + " }\n" +
			"    - { name: exec, inputs: " + argsInputs + ", " + traits + " }\n" +
			"    - { name: risky, inputs: " + inputs + ", traits: { effect: write, reversibility: irreversible, privilege: user } }\n",
	}
}

// ws is a workspace with its own home, configuration and state folders.
type ws struct {
	t   *testing.T
	dir string
	// onServer has the commands run on the kernel of a server.
	onServer bool
}

func newWS(t *testing.T) *ws {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "cfg"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(base, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(base, "cache"))
	// The socket path stays short.
	run, err := os.MkdirTemp("/tmp", "u")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	t.Setenv("XDG_RUNTIME_DIR", run)
	t.Setenv("UP1X_FILE", "")
	for _, m := range []string{"UP1X_AGENT", "AI_AGENT", "CLAUDECODE", "GEMINI_CLI", "CURSOR_AGENT", "UP1X_LAYER"} {
		t.Setenv(m, "")
	}
	w := &ws{t: t, dir: filepath.Join(base, "shop")}
	// doctor never sees the sudoers of the machine that runs the tests.
	w.sudo("echo 'sudo: a password is required' >&2; exit 1")
	t.Setenv("PATH", filepath.Join(base, "bin")+string(filepath.ListSeparator)+os.Getenv("PATH"))
	for name, content := range files() {
		w.write(name, content, 0o600)
	}
	data, err := os.ReadFile(testPlugin)
	if err != nil {
		t.Fatal(err)
	}
	w.write("pkgs/machines/bin/plugin", string(data), 0o700)
	cfg, _ := json.Marshal(map[string]any{"kinds": []string{"Machine"}, "actions": []string{"apply", "remove", "run", "exec", "risky"}})
	w.write("pkgs/machines/bin/plugin.json", string(cfg), 0o600)
	t.Cleanup(w.stopKernel)
	return w
}

func (w *ws) write(name, content string, mode os.FileMode) {
	w.t.Helper()
	p := filepath.Join(w.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		w.t.Fatal(err)
	}
}

// stopKernel stops the kernel the commands started, if any.
func (w *ws) stopKernel() {
	loc, err := storeloc.Find(w.dir)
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
		if _, ok, _ := daemon.ReadInfo(loc.Dir); !ok || ctx.Err() != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type result struct {
	code           int
	stdout, stderr string
	// hiddenKept reports whether a line read at the hidden prompt was
	// left in memory, not cleared with zeros.
	hiddenKept bool
}

type opts struct {
	env      []string
	stdin    string
	terminal bool
	// hidden, when set, is what the user types at a hidden prompt on a
	// terminal.
	hidden *string
	// in, when set, is the standard input in place of stdin.
	in io.Reader
}

func (w *ws) up1x(o opts, args ...string) result {
	w.t.Helper()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	env := &cli.Env{
		Args: append([]string{args[0], "-C", w.dir}, args[1:]...), Stdin: strings.NewReader(o.stdin),
		Stdout: &out, Stderr: &errOut, Environ: append(os.Environ(), o.env...),
		Version: "1.0.0", Program: self, Terminal: func() bool { return o.terminal },
		// A restore never reaches the keyring of the machine that runs the tests.
		Keyring: secret.NoKeyring{},
	}
	if o.in != nil {
		env.Stdin = o.in
	}
	var read [][]byte
	if o.hidden != nil {
		env.StdinTerminal = func() bool { return true }
		env.ReadHidden = func() ([]byte, error) {
			read = append(read, []byte(*o.hidden))
			return read[len(read)-1], nil
		}
	}
	if args[0] == "run" {
		// -C goes before --, which ends the flags.
		env.Args = append([]string{"run", "-C", w.dir}, args[1:]...)
	}
	ctx, cancel := context.WithTimeout(w.t.Context(), time.Minute)
	defer cancel()
	run := cli.Run
	if w.onServer {
		run = cli.RunOnServer
	}
	code := run(ctx, env)
	kept := slices.ContainsFunc(read, func(b []byte) bool { return slices.ContainsFunc(b, func(c byte) bool { return c != 0 }) })
	return result{code: code, stdout: out.String(), stderr: errOut.String(), hiddenKept: kept}
}

func (w *ws) must(args ...string) result {
	w.t.Helper()
	r := w.up1x(opts{}, args...)
	if r.code != 0 {
		w.t.Fatalf("up1x %s = %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r
}

// applied is a workspace that has been trusted and applied.
func applied(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	w.must("trust")
	r := w.must("apply")
	if !strings.Contains(r.stdout, "Succeeded") {
		t.Fatalf("apply printed %q, want the converge Succeeded", r.stdout)
	}
	return w
}

func TestTrustApplyAndGet(t *testing.T) {
	w := applied(t)
	table := w.must("get", "machines")
	if !strings.Contains(table.stdout, "NAME") || !strings.Contains(table.stdout, "SIZE") || !strings.Contains(table.stdout, "m1") {
		t.Errorf("get machines printed %q, want a table with its columns", table.stdout)
	}
	// -o json is what api/get answers, exactly.
	got := w.must("get", "m/m1", "-o", "json").stdout
	loc, err := storeloc.Find(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := daemon.Dial(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Call(t.Context(), api.MethodHello, api.HelloParams{Surface: "cli"}, nil); err != nil {
		t.Fatal(err)
	}
	var raw json.RawMessage
	if err := c.Call(t.Context(), api.MethodGet, api.GetParams{APIVersion: "machines.example.com/v1", Kind: "Machine", Name: "m1"}, &raw); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(got) != string(raw) {
		t.Errorf("get -o json = %s, want %s", got, raw)
	}
	if y := w.must("get", "machine/m1", "-o", "yaml").stdout; !strings.Contains(y, "size: 1") {
		t.Errorf("get -o yaml = %q, want size: 1", y)
	}
}

func TestRunPassesTheArgumentsAfterTheDashes(t *testing.T) {
	w := applied(t)
	w.must("run", "machine/m1", "exec", "--", "df", "-h")
	// The default action runs without one named.
	w.must("run", "machine/m1")
	r := w.up1x(opts{}, "run", "machine/m1", "run", "--", "df")
	if r.code != cli.ExitUsage {
		t.Errorf("-- to an action without x-up1x-args = %d, want 2: %s", r.code, r.stderr)
	}
}

func TestARunAwaitingApprovalWithoutATerminal(t *testing.T) {
	w := applied(t)
	r := w.up1x(opts{}, "run", "machine/m1", "risky")
	if r.code != cli.ExitAwaiting || !strings.Contains(r.stdout, "up1x approve") {
		t.Fatalf("run risky = %d %q, want 4 and the approve command", r.code, r.stdout)
	}
	name := r.stdout[strings.LastIndex(r.stdout, "up1x approve ")+len("up1x approve "):]
	name = strings.TrimSpace(name)
	// A short id is enough.
	if a := w.up1x(opts{}, "approve", name[len(name)-8:]); a.code != 0 {
		t.Errorf("approve = %d %s %s", a.code, a.stdout, a.stderr)
	}
}

func TestCancelEndsARunThatAwaitsAnApproval(t *testing.T) {
	w := applied(t)
	name := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	if phase, _ := w.runPhase(name); phase != "AwaitingInput" {
		t.Fatalf("the Run is %s before the cancel, want AwaitingInput", phase)
	}
	r := w.up1x(opts{}, "cancel", name)
	if r.code != 0 || !strings.Contains(r.stdout, name[len(name)-8:]+" cancelled") {
		t.Errorf("cancel = %d %q %q, want 0 and the Run cancelled", r.code, r.stdout, r.stderr)
	}
	if phase, _ := w.runPhase(name); phase != "Cancelled" {
		t.Errorf("the Run is %s after the cancel, want Cancelled", phase)
	}
}

func TestCancelOfARunBeingInvokedSaysItIsRequested(t *testing.T) {
	w := applied(t)
	gate := filepath.Join(t.TempDir(), "gate")
	done := make(chan result, 1)
	go func() {
		done <- w.up1x(opts{}, "run", "machine/m1", "run", "--with", "do=emit", "--with", "wait="+gate)
	}()
	// A Run is Running shortly before its invoke: the plugin tells when it
	// has the action, which it then holds until it is cancelled.
	for ; ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(gate + ".started"); err == nil {
			break
		}
		if len(done) > 0 {
			t.Fatalf("the Run ended before the cancel: %+v", <-done)
		}
	}
	name := w.runningRun("run")
	r := w.up1x(opts{}, "cancel", name)
	if want := "cancel of run/…" + name[len(name)-8:] + " requested\n"; r.code != 0 || r.stdout != want {
		t.Errorf("cancel = %d %q %q, want 0 and %q", r.code, r.stdout, r.stderr, want)
	}
	<-done
	if phase, _ := w.runPhase(name); phase != "Cancelled" {
		t.Errorf("the Run ended %s, want Cancelled", phase)
	}
}

func TestAnAgentIsNeverAskedOnATerminal(t *testing.T) {
	w := applied(t)
	r := w.up1x(opts{terminal: true, stdin: "y\n", env: []string{"CLAUDECODE=1"}}, "run", "machine/m1", "risky")
	if r.code != cli.ExitAwaiting || strings.Contains(r.stdout, "[y/N]") {
		t.Errorf("an agent on a terminal = %d %q, want 4 without a question", r.code, r.stdout)
	}
	// A person on a terminal is asked, and approves.
	p := w.up1x(opts{terminal: true, stdin: "y\n"}, "run", "machine/m1", "risky")
	if p.code != 0 || !strings.Contains(p.stdout, "[y/N]") {
		t.Errorf("a person on a terminal = %d %q, want the question and 0", p.code, p.stdout)
	}
}

// asWritten is a standard input that gives a question one line at a time.
func asWritten(lines string) io.Reader { return iotest.OneByteReader(strings.NewReader(lines)) }

// awaited returns the full name of the Run that r says awaits an approval.
func (w *ws) awaited(r result) string {
	w.t.Helper()
	if r.code != cli.ExitAwaiting {
		w.t.Fatalf("the command = %d %q %q, want 4", r.code, r.stdout, r.stderr)
	}
	return strings.TrimSpace(r.stdout[strings.LastIndex(r.stdout, " ")+1:])
}

func TestAnApprovalShowsWhatItIsAboutOnce(t *testing.T) {
	for _, profile := range []string{"local", "serve"} {
		t.Run(profile, func(t *testing.T) {
			w := newWS(t)
			w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "name: shop }", "name: shop, profile: "+profile+" }\npolicies: [{ name: ops, kind: Machine, action: risky, approve: ops }]", 1), 0o600)
			w.must("trust")
			w.must("apply")
			shown := func(what, out string) {
				t.Helper()
				for _, want := range []string{"risky of Machine/m1, asked by user:", "traits: write, irreversible, not idempotent, no dry run, user", "note: the plugin gives no preview of this action"} {
					if strings.Count(out, want) != 1 {
						t.Errorf("%s printed %q, want %q in it once", what, out, want)
					}
				}
			}
			r := w.up1x(opts{terminal: true, in: asWritten("y\ny\n")}, "run", "machine/m1", "risky")
			if r.code != 0 || strings.Count(r.stdout, "[y/N]") != 2 || strings.Index(r.stdout, "note:") > strings.Index(r.stdout, "[y/N]") {
				t.Errorf("a person on a terminal = %d %q %q, want the summary, then two questions, and 0", r.code, r.stdout, r.stderr)
			}
			shown("the questions", r.stdout)
			shown("approve", w.must("approve", w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))).stdout)

			// One no denies the Run, so nothing else is asked or answered.
			if r = w.up1x(opts{terminal: true, in: asWritten("n\ny\n")}, "run", "machine/m1", "risky"); r.code != cli.ExitDenied || strings.Count(r.stdout, "[y/N]") != 1 {
				t.Errorf("a no = %d %q %q, want one question and 3", r.code, r.stdout, r.stderr)
			}
			w.must("approve", "--reject", w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky")))
		})
	}
}

// serve applies the workspace to a kernel of a server, which runs until the
// test ends.
func (w *ws) serve() {
	w.t.Helper()
	w.must("trust")
	w.must("apply")
	w.stopKernel()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(w.t.Context()))
	done := make(chan error, 1)
	go func() {
		for {
			err := daemon.Run(ctx, daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Program: self, Keyring: secret.NoKeyring{}, Serve: true})
			if !errors.Is(err, daemon.ErrRunning) || ctx.Err() != nil {
				done <- err
				return
			}
			time.Sleep(20 * time.Millisecond) // The kernel that stopped still holds the store.
		}
	}()
	w.t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			w.t.Errorf("kernel: %v", err)
		}
	})
	loc, err := storeloc.Find(w.dir)
	if err != nil {
		w.t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok, _ := daemon.ReadInfo(loc.Dir); ok {
			break
		}
		if time.Now().After(deadline) {
			w.t.Fatal("the kernel does not start")
		}
	}
	w.onServer = true
	w.must("apply", "--save-only")
}

func TestAnAnswerThatDoesNotCountLeavesTheOthersToGive(t *testing.T) {
	w := newWS(t)
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	me := "user:" + u.Username
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "name: shop }", "name: shop }\ngroups: { finance: [\"user:siti\"], two: [\"user:siti\", \""+me+"\"] }\npolicies:\n"+
		"  - { name: pay, kind: Machine, action: run, approve: finance }", 1)+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: two }\nspec: { match: { kinds: [machines.example.com/Machine], actions: [exec] }, decision: require, "+
		"require: { input: { type: approval, from: [\"group:two\"], quorum: 2, selfApprove: true } } }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\""+me+"\", \"agent:"+u.Username+"\"] }\n", 0o600)
	w.serve()
	phase := func(run string) string {
		t.Helper()
		var r struct{ Status struct{ Phase string } }
		if err := json.Unmarshal([]byte(w.must("get", "run/"+run, "-o", "json").stdout), &r); err != nil {
			t.Fatal(err)
		}
		return r.Status.Phase
	}

	// finance has to approve what the agent runs, and anyone who may.
	agents := w.awaited(w.up1x(opts{env: []string{"CLAUDECODE=1"}}, "run", "machine/m1", "run"))
	r := w.up1x(opts{terminal: true, in: asWritten("\n\n")}, "approve", agents)
	if r.code != cli.ExitAwaiting || !strings.Contains(r.stderr, "NotAsked") || strings.Contains(r.stdout, "[y/N]") {
		t.Errorf("approve = %d %q %q, want the refusal told, no question, and 4", r.code, r.stdout, r.stderr)
	}
	if got := w.must("get", "inputs", "-o", "json").stdout; strings.Count(got, `"phase":"Satisfied"`) != 1 {
		t.Errorf("the Inputs are %s, want the second answered", got)
	}
	// Nothing is left for the caller: the first refusal fails the command.
	if r = w.up1x(opts{}, "approve", agents); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "NotAsked") {
		t.Errorf("approve again = %d %q %q, want 3", r.code, r.stdout, r.stderr)
	}

	// So does run at a terminal, once its question is answered in vain.
	if r = w.up1x(opts{terminal: true, in: asWritten("y\n")}, "run", "machine/m1", "run"); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "NotAsked") || strings.Count(r.stdout, "[y/N]") != 1 {
		t.Errorf("run = %d %q %q, want one question, the refusal and 3", r.code, r.stdout, r.stderr)
	}

	// The question comes once, though the quorum leaves the Input Pending.
	r = w.up1x(opts{terminal: true, in: asWritten("y\n\n")}, "run", "machine/m1", "exec")
	mine := w.awaited(r)
	if strings.Count(r.stdout, "[y/N]") != 1 {
		t.Errorf("run printed %q, want one question", r.stdout)
	}
	if r = w.up1x(opts{terminal: true, in: asWritten("\n")}, "approve", mine); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "AlreadyApproved") || strings.Contains(r.stdout, "[y/N]") {
		t.Errorf("a second approval = %d %q %q, want the refusal and 2", r.code, r.stdout, r.stderr)
	}
	other := w.awaited(w.up1x(opts{}, "run", "machine/m1", "exec"))
	if r = w.up1x(opts{terminal: true, in: asWritten("\n")}, "approve", other); r.code != cli.ExitAwaiting || strings.Contains(r.stdout, "[y/N]") {
		t.Errorf("approve = %d %q %q, want no question about what it answered, and 4", r.code, r.stdout, r.stderr)
	}
	for _, name := range []string{agents, mine, other} {
		if got := phase(name); got != "AwaitingInput" {
			t.Errorf("run %s is %s, want AwaitingInput", name, got)
		}
	}

	// Of the Runs of one apply, a refusal leaves the next one to answer.
	doc, err := os.ReadFile(filepath.Join(w.dir, "up1x.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	for name, from := range map[string]string{"m2": "group:finance", "m3": me} {
		text += "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: " + name + " }\nspec: { size: 1 }\n" +
			"---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: " + name + " }\nspec: { match: { kinds: [machines.example.com/Machine], names: [machine/" + name + "] }, decision: require, " +
			"require: { input: { type: approval, from: [\"" + from + "\"], selfApprove: true } } }\n"
	}
	w.write("up1x.yaml", text, 0o600)
	if r = w.up1x(opts{}, "apply"); r.code != cli.ExitAwaiting {
		t.Fatalf("apply = %d %q %q, want 4", r.code, r.stdout, r.stderr)
	}
	var list struct {
		Items []struct {
			Metadata struct{ Name string }
			Spec     struct {
				Target   struct{ Name string }
				CausedBy struct{ Apply struct{ ID string } }
			}
		}
	}
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
		t.Fatal(err)
	}
	runs, id := map[string]string{}, ""
	for _, o := range list.Items {
		if n := o.Spec.Target.Name; n == "m2" || n == "m3" {
			runs[n], id = o.Metadata.Name, o.Spec.CausedBy.Apply.ID
		}
	}
	if r = w.up1x(opts{}, "approve", "--apply", id); r.code != cli.ExitAwaiting || !strings.Contains(r.stderr, "NotAsked") {
		t.Errorf("approve --apply = %d %q %q, want the refusal told and 4", r.code, r.stdout, r.stderr)
	}
	if m2, m3 := phase(runs["m2"]), phase(runs["m3"]); m2 != "AwaitingInput" || m3 == "AwaitingInput" {
		t.Errorf("the Runs are %s and %s, want only the first AwaitingInput", m2, m3)
	}
}

func TestTwoLayersAreAUsageError(t *testing.T) {
	w := newWS(t)
	if r := w.up1x(opts{}, "apply", "--layer", "a", "--layer", "b"); r.code != cli.ExitUsage {
		t.Errorf("--layer twice = %d, want 2", r.code)
	}
}

func TestDevelopmentModeIsWarnedEverywhere(t *testing.T) {
	w := newWS(t)
	cfg := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "up1x")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte("dev: { officialSources: ["+w.dir+"] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := w.up1x(opts{}, "doctor"); !strings.Contains(r.stdout, "development mode") || !strings.Contains(r.stderr, "development mode") {
		t.Errorf("doctor = %q %q, want the warning in both", r.stdout, r.stderr)
	}
	if r := w.up1x(opts{}, "trust"); !strings.Contains(r.stderr, "development mode") {
		t.Errorf("trust stderr = %q, want the warning", r.stderr)
	}
}

func TestApplyNeedsTrustWithoutATerminal(t *testing.T) {
	w := newWS(t)
	r := w.up1x(opts{}, "apply")
	if r.code != cli.ExitDenied || !strings.Contains(r.stderr, "up1x trust") {
		t.Errorf("apply of an untrusted workspace = %d %q, want 3 naming up1x trust", r.code, r.stderr)
	}
	a := w.up1x(opts{env: []string{"UP1X_AGENT=1"}}, "trust")
	if a.code != cli.ExitDenied {
		t.Errorf("trust by an agent = %d %q, want 3", a.code, a.stderr)
	}
}

// gitPackage makes a repository of the Package name, which the .gitconfig of
// the HOME of the test puts in place of github.com/acme/<name>, with the tag
// of version, and returns its commit.
func (w *ws) gitPackage(name, version string) string {
	w.t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), "host", "acme", name)
	config := "[user]\n\tname = Test\n\temail = test@example.com\n" +
		"[url \"file://" + filepath.Dir(filepath.Dir(dir)) + "/\"]\n\tinsteadOf = https://github.com/\n"
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".gitconfig"), []byte(config), 0o600); err != nil {
		w.t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "up1x-package.yaml"), []byte("package: { name: "+name+", version: "+version+" }\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	var out []byte
	for _, args := range [][]string{{"init", "--quiet", "--initial-branch=main"}, {"add", "--all"}, {"commit", "--quiet", "--message=first"}, {"tag", "v" + version}, {"rev-parse", "HEAD"}} {
		cmd := exec.CommandContext(w.t.Context(), "git", args...)
		cmd.Dir = dir
		var err error
		if out, err = cmd.CombinedOutput(); err != nil {
			w.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return strings.TrimSpace(string(out))
}

func TestAPackageFromGitOnTheCommandLine(t *testing.T) {
	w := newWS(t)
	id := w.gitPackage("motd", "0.0.3")
	w.gitPackage("blog", "1.0.0")
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", `[./pkgs/machines, "github.com/acme/motd@^0.0.3", "git+https://github.com/acme/blog@main"]`, 1), 0o600)

	if r := w.up1x(opts{}, "trust", "--offline"); r.code == 0 || !strings.Contains(r.stderr, "without --offline") {
		t.Errorf("trust --offline = %d %q, want a failure that names --offline", r.code, r.stderr)
	}
	r := w.must("trust")
	if !strings.Contains(r.stdout, "commit: "+id) || !strings.Contains(r.stderr, "follows main") {
		t.Errorf("trust = %q %q, want the commit and a warning about the branch", r.stdout, r.stderr)
	}
	w.must("apply", "--locked", "--offline")
	if err := os.RemoveAll(filepath.Join(os.Getenv("XDG_CACHE_HOME"), "up1x")); err != nil {
		t.Fatal(err)
	}
	if r := w.up1x(opts{}, "apply", "--offline"); r.code == 0 || !strings.Contains(r.stderr, id+" is not in the cache") {
		t.Errorf("apply --offline without a cache = %d %q, want a failure that names the commit", r.code, r.stderr)
	}
	if r := w.up1x(opts{}, "doctor"); !strings.Contains(r.stdout, "github.com/acme/motd@^0.0.3: ^ at 0.0.x matches that one version only") {
		t.Errorf("doctor = %q, want a warning about ^ at 0.0.x", r.stdout)
	}
}

func TestATableThatChangedWhileItWasReadIsAskedAboutAgain(t *testing.T) {
	w := newWS(t)
	w.must("trust")
	w.gitPackage("blog", "1.0.0")
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", `[./pkgs/machines, "git+https://github.com/acme/blog@main"]`, 1), 0o600)
	// The branch moves when the question is asked: the answer is for the
	// table before.
	repo := filepath.Join(os.Getenv("HOME"), "host", "acme", "blog")
	move := readFunc(func(p []byte) (int, error) {
		cmd := exec.CommandContext(t.Context(), "git", "commit", "--quiet", "--allow-empty", "--message=more")
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("git commit: %v\n%s", err, out)
		}
		return copy(p, "y\n"), nil
	})
	r := w.up1x(opts{terminal: true, in: io.MultiReader(io.LimitReader(move, 2), strings.NewReader("y\n"))}, "apply")
	if r.code != 0 || strings.Count(r.stdout, "[y/N]") != 2 || strings.Count(r.stdout, "commit: ") != 2 {
		t.Errorf("apply = %d %q %q, want two tables and two questions", r.code, r.stdout, r.stderr)
	}
	if data, err := os.ReadFile(filepath.Join(w.dir, "up1x.lock")); err != nil || !strings.Contains(string(data), "name: blog") {
		t.Errorf("up1x.lock = %s, %v; want blog", data, err)
	}
	// Without another answer, nothing is applied and the command says so.
	w.gitPackage("more", "1.0.0")
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", `[./pkgs/machines, "git+https://github.com/acme/more@main"]`, 1), 0o600)
	repo = filepath.Join(os.Getenv("HOME"), "host", "acme", "more")
	if r := w.up1x(opts{terminal: true, in: io.LimitReader(move, 2)}, "apply"); r.code != cli.ExitFailed || strings.Contains(r.stdout, "no changes") {
		t.Errorf("apply with one answer = %d %q, want 1", r.code, r.stdout)
	}
}

// readFunc is a reader that is a function.
type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func TestBuildingAPackageIsNotSupportedYet(t *testing.T) {
	w := newWS(t)
	for _, cmd := range []string{"apply", "trust"} {
		if r := w.up1x(opts{}, cmd, "--build"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "--build is not supported yet") {
			t.Errorf("%s --build = %d %q, want 2 and that it is not supported yet", cmd, r.code, r.stderr)
		}
	}
}

func TestPackageBuildWritesAReleaseWithoutAWorkspace(t *testing.T) {
	w := newWS(t)
	t.Setenv("UP1X_FILE", "missing.yaml")
	if err := os.Remove(filepath.Join(w.dir, "up1x.yaml")); err != nil {
		t.Fatal(err)
	}
	const tail = " is valid; with this release its content has the digest sha256:"
	r := w.must("package", "build", "-f", "pkgs/machines/up1x-package.yaml", "--os", "linux", "--arch=amd64")
	for _, name := range []string{"machines_1.0.0_linux_amd64.tar.gz", "machines_1.0.0_checksums.txt"} {
		file := filepath.Join(w.dir, "dist", name)
		if _, err := os.Stat(file); err != nil || !strings.Contains(r.stdout, "wrote "+file+"\n") {
			t.Errorf("package build printed %q, %v; want %s written", r.stdout, err, file)
		}
	}
	if !strings.Contains(r.stdout, "Package machines 1.0.0"+tail) {
		t.Errorf("package build printed %q, want the digest", r.stdout)
	}
	if r := w.up1x(opts{}, "package", "build", "-f", "pkgs/machines/up1x-package.yaml", "--os", "../x"); r.code != cli.ExitUsage {
		t.Errorf("an os that is none = %d %q, want 2", r.code, r.stderr)
	}

	w.write("pkgs/plain/plain.yaml", "package: { name: plain, version: 1.0.0 }\n", 0o600)
	if r := w.must("package", "build", "-f", "pkgs/plain/plain.yaml", "-o", "plain"); !strings.Contains(r.stdout, "it has no plugin") || !strings.Contains(r.stderr, "warning: an install from git reads up1x-package.yaml") {
		t.Errorf("package build of plain.yaml printed %q and %q", r.stdout, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "plain")); err == nil {
		t.Error("a Package without a plugin got a release")
	}
	for _, args := range [][]string{{"package"}, {"package", "publish"}, {"package", "build"}} {
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage {
			t.Errorf("up1x %s = %d %q, want 2", strings.Join(args, " "), r.code, r.stderr)
		}
	}
}

func TestDoctorSeesTheKernel(t *testing.T) {
	w := applied(t)
	r := w.up1x(opts{}, "doctor")
	if !strings.Contains(r.stdout, "kernel 1.0.0 runs") {
		t.Errorf("doctor = %q, want the running kernel", r.stdout)
	}
}

func TestRunRetryRetriesARunThatFailed(t *testing.T) {
	w := applied(t)
	if r := w.up1x(opts{}, "run", "machine/m1", "run", "--with", "do=fail"); r.code == 0 {
		t.Fatalf("run that fails = 0: %s", r.stdout)
	}
	runs := func() []map[string]any {
		var list struct {
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
			t.Fatal(err)
		}
		return list.Items
	}
	var failed string
	for _, r := range runs() {
		if st, _ := r["status"].(map[string]any); st["phase"] == "Failed" {
			failed = r["metadata"].(map[string]any)["name"].(string)
		}
	}
	if failed == "" {
		t.Fatal("no Run failed")
	}
	if r := w.up1x(opts{}, "run", "retry", failed[len(failed)-8:]); r.code == 0 {
		t.Errorf("retry of a Run that fails again = 0: %s", r.stdout)
	}
	retried := false
	for _, r := range runs() {
		if sp, _ := r["spec"].(map[string]any); sp["retryOf"] == failed {
			retried = true
		}
	}
	if !retried {
		t.Errorf("no Run retries %s", failed)
	}
	for _, args := range [][]string{{"run", "retry"}, {"run", "machine/m1", "--from-start"}, {"run", "retry", failed, "--with", "do=x"}} {
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage {
			t.Errorf("up1x %s = %d, want 2", strings.Join(args, " "), r.code)
		}
	}
}

func TestAdoptTakesOverAMachineThatAnotherStoreMarked(t *testing.T) {
	w := newWS(t)
	mark := filepath.Join(w.dir, "resource")
	w.write("resource", "other-store", 0o600)
	fs := files()
	const def = "pkgs/machines/defs/machine.yaml"
	d := strings.Replace(fs[def], "converge: apply, delete: remove }", "converge: apply, delete: remove, adopt: adopt }", 1)
	d = strings.Replace(d, "properties: { size: { type: integer } }", "properties: { size: { type: integer }, test: { type: object, additionalProperties: true } }", 1)
	w.write(def, d+"    - { name: adopt, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user } }\n", 0o600)
	w.write("up1x.yaml", strings.Replace(fs["up1x.yaml"], "spec: { size: 1 }", "spec: { size: 1, test: { do: mark, file: "+mark+" } }", 1), 0o600)
	cfg, _ := json.Marshal(map[string]any{"kinds": []string{"Machine"}, "actions": []string{"apply", "remove", "run", "exec", "risky", "adopt"}})
	w.write("pkgs/machines/bin/plugin.json", string(cfg), 0o600)
	w.must("trust")
	if r := w.up1x(opts{}, "apply"); r.code == 0 || !strings.Contains(r.stderr, "ScopeConflict") {
		t.Fatalf("apply of a resource of another Store = %d %q, want the Conflict", r.code, r.stderr)
	}
	if r := w.up1x(opts{}, "adopt"); r.code != cli.ExitUsage {
		t.Errorf("adopt of nothing = %d, want 2", r.code)
	}
	if r := w.must("adopt", "machine/m1"); !strings.Contains(r.stdout, "Succeeded") {
		t.Errorf("adopt = %q, want the Run Succeeded", r.stdout)
	}
	var m struct {
		Status map[string]any `json:"status"`
	}
	// The outcome of the Run goes into the Machine just after it ends.
	for deadline := time.Now().Add(10 * time.Second); m.Status["ownership"] == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := json.Unmarshal([]byte(w.must("get", "machine/m1", "-o", "json").stdout), &m); err != nil {
			t.Fatal(err)
		}
	}
	if m.Status["ownership"] != "adopted" {
		t.Errorf("status = %v, want ownership adopted", m.Status)
	}
	if r := w.must("apply"); !strings.Contains(r.stdout, "Succeeded") {
		t.Errorf("apply after the adopt = %q, want the converge Succeeded", r.stdout)
	}
	if r := w.must("adopt", "--from-scope", "other-store"); !strings.Contains(r.stdout, "Succeeded") {
		t.Errorf("adopt --from-scope of a resource already ours = %q, want Succeeded", r.stdout)
	}
}

func TestALockUpdateOnTheCommandLine(t *testing.T) {
	w := applied(t)
	lock := func() string {
		data, err := os.ReadFile(filepath.Join(w.dir, "up1x.lock"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	before := lock()
	if r := w.must("lock", "update"); !strings.Contains(r.stdout, "no changes") {
		t.Errorf("lock update without changes = %q", r.stdout)
	}
	manifest := strings.Replace(files()["pkgs/machines/up1x-package.yaml"], "1.0.0", "1.1.0", 1)
	w.write("pkgs/machines/up1x-package.yaml", manifest, 0o600)
	def := files()["pkgs/machines/defs/machine.yaml"]
	def = strings.Replace(def, "size: { type: integer }", "size: { type: integer }, color: { type: string, default: red }", 1)
	w.write("pkgs/machines/defs/machine.yaml", strings.Replace(def, "reversibility: reversible", "reversibility: irreversible", 1), 0o600)

	r := w.up1x(opts{}, "lock", "update")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "lock update in a terminal") {
		t.Errorf("lock update without a terminal = %d %q, want 2 and where to run it", r.code, r.stderr)
	}
	for _, want := range []string{
		`version changes from "1.0.0" to "1.1.0"`, "  was: 1.0.0\n",
		"action apply: write, irreversible, idempotent, no dry run, user (was write, reversible, idempotent, no dry run, user)",
		"action remove: write, reversible, idempotent, no dry run, user\n",
		"update Machine/m1 (apply)", `add /color "red"`, "run apply: write, irreversible,",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("lock update = %s\nwant it to contain %q", r.stdout, want)
		}
	}
	if r := w.up1x(opts{env: []string{"UP1X_AGENT=1"}}, "lock", "update"); r.code != cli.ExitDenied {
		t.Errorf("lock update by an agent = %d %q, want 3", r.code, r.stderr)
	}
	if r := w.up1x(opts{terminal: true, stdin: "n\n"}, "lock", "update"); r.code != cli.ExitFailed || lock() != before {
		t.Errorf("lock update refused = %d %q, want 1 and the lock as it was", r.code, r.stdout)
	}
	if r := w.up1x(opts{}, "lock", "update", "machines"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "no Package machines from git") {
		t.Errorf("lock update machines = %d %q, want 2, as it is local", r.code, r.stderr)
	}
	if r := w.must("lock", "update", "--dry-run"); !strings.Contains(r.stdout, "was: 1.0.0") || strings.Contains(r.stdout, "[y/N]") || lock() != before {
		t.Errorf("lock update --dry-run = %q, want the plan alone and the lock as it was", r.stdout)
	}
	for _, args := range [][]string{{"lock"}, {"lock", "upgrade"}, {"lock", "update", "a", "b"}} {
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "usage: up1x lock update") {
			t.Errorf("%v = %d %q, want 2 and the usage", args, r.code, r.stderr)
		}
	}
	if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "lock", "update", "--save-only"); r.code != 0 || !strings.Contains(r.stdout, "up1x.lock is updated") || !strings.Contains(lock(), "version: 1.1.0") {
		t.Errorf("lock update = %d %q %q, want the new version in the lock", r.code, r.stdout, r.stderr)
	}
}

func TestALockUpdateAsksAgainWhenAVersionComesWhileItIsRead(t *testing.T) {
	w := newWS(t)
	w.gitPackage("blog", "1.0.0")
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", `[./pkgs/machines, "git+https://github.com/acme/blog@main"]`, 1), 0o600)
	w.must("trust")
	w.must("apply")
	repo := filepath.Join(os.Getenv("HOME"), "host", "acme", "blog")
	commit := func() string {
		out, err := exec.CommandContext(t.Context(), "git", "-C", repo, "commit", "--quiet", "--allow-empty", "--message=more").CombinedOutput()
		if err != nil {
			t.Fatalf("git commit: %v\n%s", err, out)
		}
		id, err := exec.CommandContext(t.Context(), "git", "-C", repo, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(id))
	}
	commit()
	last := ""
	move := readFunc(func(p []byte) (int, error) {
		last = commit()
		return copy(p, "y\n"), nil
	})
	r := w.up1x(opts{terminal: true, in: io.MultiReader(io.LimitReader(move, 2), strings.NewReader("y\n"))}, "lock", "update", "blog")
	if r.code != 0 || strings.Count(r.stdout, "[y/N]") != 2 {
		t.Errorf("lock update = %d %q %q, want two questions", r.code, r.stdout, r.stderr)
	}
	if data, err := os.ReadFile(filepath.Join(w.dir, "up1x.lock")); err != nil || !strings.Contains(string(data), last) {
		t.Errorf("up1x.lock = %s, %v; want commit %s", data, err, last)
	}
}
