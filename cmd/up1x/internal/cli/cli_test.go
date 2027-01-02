package cli_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/ids"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/storeloc"
	"github.com/up1x/up1x/plugins"
)

// testPlugin is the program of the test plugin, built once.
var testPlugin string

// The test binary is the up1x program where programEnv is set: on a terminal
// when it is onTerminal. hiddenEnv is what the user types at its hidden
// prompts, and hiddenKept what it writes when it left that in memory, not
// cleared with zeros.
const (
	programEnv = "UP1X_TEST_PROGRAM"
	onTerminal = "terminal"
	hiddenEnv  = "UP1X_TEST_HIDDEN"
	hiddenKept = "the line read at the hidden prompt is left in memory"
)

func TestMain(m *testing.M) {
	// The test binary is also the up1x program the CLI starts kernels with,
	// and the wrapper of their plugins.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case plugin.WrapperCommand:
			os.Exit(plugin.RunWrapper(os.Args[2:]))
		case plugins.Command:
			os.Exit(plugins.Run("1.0.0", os.Args[2:], os.Stderr))
		case "kernel":
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
			code := cli.Run(ctx, &cli.Env{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Version: "1.0.0", Keyring: secret.NoKeyring{}})
			stop()
			os.Exit(code)
		}
	}
	if on := os.Getenv(programEnv); on != "" {
		os.Exit(runProgram(on == onTerminal))
	}
	// The signs of the output are those for UTF-8, wherever the tests run.
	_ = os.Setenv("LC_ALL", "C.UTF-8")
	os.Exit(runTests(m))
}

// runProgram is the main of the up1x program.
func runProgram(terminal bool) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	env := &cli.Env{
		Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, Environ: os.Environ(),
		Version: "1.0.0", Program: self, Terminal: func() bool { return terminal },
		// A restore never reaches the keyring of the machine that runs the tests.
		Keyring: secret.NoKeyring{}, Sudo: standInSudo,
	}
	if terminal {
		// A terminal gives no more than the line that is asked for.
		env.Stdin = iotest.OneByteReader(os.Stdin)
	}
	var read [][]byte
	if hidden, ok := os.LookupEnv(hiddenEnv); ok {
		env.StdinTerminal = func() bool { return true }
		env.ReadHidden = func() ([]byte, error) {
			read = append(read, []byte(hidden))
			return read[len(read)-1], nil
		}
	}
	code := cli.Run(context.Background(), env)
	if slices.ContainsFunc(read, func(b []byte) bool { return len(bytes.Trim(b, "\x00")) > 0 }) {
		fmt.Fprintln(os.Stderr, hiddenKept)
	}
	return code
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

// watchModules makes the results of the tests depend on the files of the
// modules whose programs they build, which Go does not see. Go notes the
// folders it reads only while tests run, so TestMain is too early for it.
var watchModules = sync.OnceValue(func() error {
	for _, module := range []string{"plugins", "sdk"} {
		if err := filepath.WalkDir(filepath.Join("..", "..", "..", "..", module), func(_ string, _ fs.DirEntry, err error) error { return err }); err != nil {
			return err
		}
	}
	return nil
})

const inputs = "{ type: object, properties: { do: { type: string }, input: { type: object }, token: { type: string, x-up1x-sensitive: true }, file: { type: string }, wait: { type: string }, succeedAt: { type: integer } } }"

const argsInputs = "{ type: object, properties: { argv: { type: array, items: { type: string }, x-up1x-args: true } } }"

func files() map[string]string {
	traits := "traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }"
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n" +
			"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: m1 }\nspec: { size: 1 }\n",
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Machine], actions: true }, permissions: [\"secret:resolve\"] }\n" +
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
			"    - { name: risky, inputs: " + inputs + ", traits: { effect: write, reversibility: irreversible, privilege: user, runsPrograms: false } }\n",
	}
}

// ws is a workspace with its own home, configuration and state folders.
type ws struct {
	t   *testing.T
	dir string
	// env is the environment of the commands, each a process of its own.
	// Without it they run in the test process, which has that environment.
	env []string
	// listen is where serve listens on the network, if anywhere.
	listen string
}

func newWS(t *testing.T) *ws {
	t.Helper()
	w, env := makeWS(t)
	w.env = append(os.Environ(), env...)
	return w
}

// newWSInProcess is newWS with the commands run in the test process, for a
// test that gives them what another process cannot take. It sets the
// environment of the test process, so such a test is not parallel.
func newWSInProcess(t *testing.T) *ws {
	t.Helper()
	w, env := makeWS(t)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	return w
}

// makeWS makes a workspace, and the environment of its commands.
func makeWS(t *testing.T) (w *ws, env []string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The socket path stays short.
	run, err := os.MkdirTemp("/tmp", "u")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(run) })
	env = []string{
		"HOME=" + base, "UP1X_HOME=", "XDG_RUNTIME_DIR=" + run,
		"PATH=" + filepath.Join(base, "bin") + string(filepath.ListSeparator) + os.Getenv("PATH"),
	}
	for _, name := range []string{"UP1X_FILE", "UP1X_AGENT", "AI_AGENT", "CLAUDECODE", "GEMINI_CLI", "CURSOR_AGENT", "UP1X_LAYER"} {
		env = append(env, name+"=")
	}
	// A test that wants escapes on its terminal says so.
	env = append(env, "TERM=dumb")
	w = &ws{t: t, dir: filepath.Join(base, "shop")}
	// doctor never sees the sudoers of the machine that runs the tests.
	w.sudo("echo 'sudo: a password is required' >&2; exit 1")
	for name, content := range files() {
		w.write(name, content, 0o600)
	}
	if err := watchModules(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(testPlugin)
	if err != nil {
		t.Fatal(err)
	}
	w.write("pkgs/machines/bin/plugin", string(data), 0o700)
	cfg, _ := json.Marshal(map[string]any{"kinds": []string{"Machine"}, "actions": []string{"apply", "remove", "run", "exec", "risky"}})
	w.write("pkgs/machines/bin/plugin.json", string(cfg), 0o600)
	t.Cleanup(w.stopKernel)
	return w, env
}

// home returns the home folder of the user of w.
func (w *ws) home() string { return filepath.Dir(w.dir) }

// location returns where the store of w is, once a command has made it: a
// store made here would go to the state folder of the user who runs the
// tests.
func (w *ws) location() (*storeloc.Location, error) {
	if _, err := os.Stat(filepath.Join(w.dir, storeloc.MetaFolder, storeloc.StorePathFile)); err != nil {
		return nil, err
	}
	return storeloc.Find(w.dir)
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
	pid := c.Status.PID
	_ = c.Call(ctx, daemon.MethodShutdown, nil, nil)
	_ = c.Close()
	for {
		// It writes to the folder of its store until it has ended.
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		if ctx.Err() != nil {
			w.t.Error("the kernel does not stop")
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
	// in, when set, is the standard input in place of stdin, of a command
	// that runs in the test process.
	in io.Reader
}

func (w *ws) up1x(o opts, args ...string) result {
	w.t.Helper()
	line := append([]string{args[0], "-C", w.dir}, args[1:]...)
	ctx, cancel := context.WithTimeout(w.t.Context(), time.Minute)
	defer cancel()
	if w.env == nil {
		return w.inProcess(ctx, o, line)
	}
	if o.in != nil {
		w.t.Error("a command that is a process of its own takes no reader")
	}
	cmd := w.command(ctx, o, line...)
	cmd.Stdin = strings.NewReader(o.stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil && (cmd.ProcessState == nil || !cmd.ProcessState.Exited()) {
		w.t.Errorf("up1x %s: %v", strings.Join(args, " "), err)
		return result{code: -1, stdout: out.String(), stderr: errOut.String()}
	}
	w.sound(errOut.String())
	return result{code: cmd.ProcessState.ExitCode(), stdout: out.String(), stderr: errOut.String(), hiddenKept: strings.Contains(errOut.String(), hiddenKept)}
}

// sound fails the test when stderr, of the up1x program, tells of a data race
// or a panic: its exit code may be the one that the test wants all the same.
func (w *ws) sound(stderr string) {
	w.t.Helper()
	if strings.Contains(stderr, "WARNING: DATA RACE") || strings.Contains(stderr, "[running]:") {
		w.t.Errorf("up1x is broken:\n%s", stderr)
	}
}

// command returns the up1x program with args.
func (w *ws) command(ctx context.Context, o opts, args ...string) *exec.Cmd {
	w.t.Helper()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, self, args...)
	on := "no " + onTerminal
	if o.terminal {
		on = onTerminal
	}
	// The race detector would hold up the end of each command by a second.
	cmd.Env = append(slices.Concat(w.env, o.env), programEnv+"="+on, "GORACE=atexit_sleep_ms=0")
	if o.hidden != nil {
		cmd.Env = append(cmd.Env, hiddenEnv+"="+*o.hidden)
	}
	return cmd
}

// inProcess runs up1x with args in the test process.
func (w *ws) inProcess(ctx context.Context, o opts, args []string) result {
	w.t.Helper()
	self, err := os.Executable()
	if err != nil {
		w.t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	env := &cli.Env{
		Args: args, Stdin: strings.NewReader(o.stdin), Stdout: &out, Stderr: &errOut, Environ: append(os.Environ(), o.env...),
		Version: "1.0.0", Program: self, Terminal: func() bool { return o.terminal }, Keyring: secret.NoKeyring{}, Sudo: standInSudo,
	}
	if o.in != nil {
		env.Stdin = o.in
	}
	code := cli.Run(ctx, env)
	return result{code: code, stdout: out.String(), stderr: errOut.String()}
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
	if !strings.Contains(r.stdout, "✓ machine/m1 apply") {
		t.Fatalf("apply printed %q, want the converge Succeeded", r.stdout)
	}
	return w
}

func TestTrustApplyAndGet(t *testing.T) {
	t.Parallel()
	w := applied(t)
	table := w.must("get", "machines")
	if !strings.Contains(table.stdout, "NAME") || !strings.Contains(table.stdout, "SIZE") || !strings.Contains(table.stdout, "m1") {
		t.Errorf("get machines printed %q, want a table with its columns", table.stdout)
	}
	// The kernel kinds have columns too, and a Run no condition Ready.
	runs := strings.Split(w.must("get", "runs").stdout, "\n")
	if want := []string{"RUN", "TARGET", "ACTION", "PHASE", "BY", "WHEN", "TOOK"}; !slices.Equal(strings.Fields(runs[0]), want) {
		t.Errorf("get runs has the columns %q, want %v", runs[0], want)
	}
	if f := strings.Fields(runs[1]); len(f) != 8 || len(f[0]) != 8 || !slices.Equal(f[1:4], []string{"machine/m1", "apply", "Succeeded"}) || !strings.HasPrefix(f[4], "user:") || f[6] != "ago" {
		t.Errorf("get runs printed %q, want the converge of m1", runs[1])
	}
	if p := w.must("get", "packages").stdout; !strings.Contains(p, "./pkgs/machines") || !strings.Contains(p, "1.0.0") {
		t.Errorf("get packages printed %q, want the version and the source", p)
	}
	// -o json is what api/get answers, exactly.
	got := w.must("get", "m/m1", "-o", "json").stdout
	loc, err := w.location()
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
	t.Parallel()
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
	t.Parallel()
	w := applied(t)
	r := w.up1x(opts{}, "run", "machine/m1", "risky")
	if r.code != cli.ExitAwaiting || !strings.Contains(r.stderr, "up1x approve") {
		t.Fatalf("run risky = %d %q, want 4 and the approve command", r.code, r.stderr)
	}
	name := w.awaited(r)
	// A short id is enough.
	if a := w.up1x(opts{}, "approve", name[len(name)-8:]); a.code != 0 {
		t.Errorf("approve = %d %s %s", a.code, a.stdout, a.stderr)
	}
}

func TestCancelByNameListsTheRunsWhenMoreThanOneGoesOn(t *testing.T) {
	t.Parallel()
	w := applied(t)
	first := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	second := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	short := func(run string) string { return run[len(run)-8:] }
	r := w.up1x(opts{}, "cancel", "m/m1")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "machine/m1 has 2 Runs that have not ended") ||
		!strings.Contains(r.stderr, short(first)+" (machine/m1 risky ") || !strings.Contains(r.stderr, short(second)+" (machine/m1 risky ") {
		t.Errorf("cancel of two = %d %q, want 2 with both ids", r.code, r.stderr)
	}
	w.must("cancel", short(first))
	// One is left, which awaits an approval.
	if r := w.must("cancel", "m1"); r.stdout != "machine/m1 risky ("+short(second)+") cancelled\n" {
		t.Errorf("cancel m1 = %q, want the Run that is left", r.stdout)
	}
	for _, name := range []string{first, second} {
		if phase, _ := w.runPhase(name); phase != "Cancelled" {
			t.Errorf("the Run %s is %s, want Cancelled", name, phase)
		}
	}
	w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	if r := w.up1x(opts{}, "cancel", "m1", "-o", "json"); r.code != 0 || !strings.Contains(r.stdout, `"phase":"Cancelled"`) {
		t.Errorf("cancel m1 -o json = %d %s, want how the Run stands", r.code, r.stdout)
	}
}

func TestCancelEndsARunThatAwaitsAnApproval(t *testing.T) {
	t.Parallel()
	w := applied(t)
	name := w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))
	if phase, _ := w.runPhase(name); phase != "AwaitingInput" {
		t.Fatalf("the Run is %s before the cancel, want AwaitingInput", phase)
	}
	r := w.up1x(opts{}, "cancel", name)
	if r.code != 0 || !strings.Contains(r.stdout, "machine/m1 risky ("+name[len(name)-8:]+") cancelled\n") {
		t.Errorf("cancel = %d %q %q, want 0 and the Run cancelled", r.code, r.stdout, r.stderr)
	}
	if phase, _ := w.runPhase(name); phase != "Cancelled" {
		t.Errorf("the Run is %s after the cancel, want Cancelled", phase)
	}
}

func TestCancelOfARunBeingInvokedSaysItIsRequested(t *testing.T) {
	t.Parallel()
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
	if want := "cancel of machine/m1 (" + name[len(name)-8:] + ") requested\n"; r.code != 0 || r.stdout != want {
		t.Errorf("cancel = %d %q %q, want 0 and %q", r.code, r.stdout, r.stderr, want)
	}
	<-done
	if phase, _ := w.runPhase(name); phase != "Cancelled" {
		t.Errorf("the Run ended %s, want Cancelled", phase)
	}
}

func TestAnAgentIsNeverAskedOnATerminal(t *testing.T) {
	t.Parallel()
	w := applied(t)
	r := w.up1x(opts{terminal: true, stdin: "y\n", env: []string{"CLAUDECODE=1"}}, "run", "machine/m1", "risky")
	if r.code != cli.ExitAwaiting || strings.Contains(r.stderr, question) {
		t.Errorf("an agent on a terminal = %d %q, want 4 without a question", r.code, r.stderr)
	}
	// A person on a terminal is asked, and approves.
	p := w.up1x(opts{terminal: true, stdin: "y\n"}, "run", "machine/m1", "risky")
	if p.code != 0 || !strings.Contains(p.stderr, question) {
		t.Errorf("a person on a terminal = %d %q, want the question and 0", p.code, p.stderr)
	}
}

func TestLogsPrintsALogThatOneMessageCannotHold(t *testing.T) {
	t.Parallel()
	w := applied(t)
	last := w.lastRun()
	uid, _ := last["metadata"].(map[string]any)["uid"].(string)
	before := w.must("logs", name(last)).stdout
	w.stopKernel()
	s, _ := w.openStore()
	want := strings.Builder{}
	want.WriteString(before)
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		for i := range jsonrpc.MaxMessageSize/(32<<10) + 1 {
			chunk := strings.Repeat(string(rune('a'+i%26)), 32<<10)
			want.WriteString(chunk)
			if _, err := tx.AppendLog(t.Context(), uid, "stdout", []byte(chunk)); err != nil {
				return err
			}
		}
		return nil
	})
	if err := errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"logs", name(last)}, {"logs", name(last), "--follow"}} {
		if got := w.must(args...).stdout; got != want.String() {
			t.Errorf("up1x %v printed %d bytes, want the %d of the log", args, len(got), want.Len())
		}
	}
}

func TestAnEphemeralRunIsFollowedWhileItRuns(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "spec: { size: 1 }", "spec: { size: 1, token: { secret: plain, key: value } }", 1)+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: plain }\nspec: {}\n", 0o600)
	w.write(machine, strings.Replace(files()[machine], "size: { type: integer } } }", "size: { type: integer }, token: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } } } }", 1)+
		"    - { name: quiet, logs: ephemeral, inputs: { type: object, additionalProperties: true }, traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n", 0o600)
	w.write("pkgs/machines/bin/plugin.json", `{"kinds": ["Machine"], "actions": ["apply", "remove", "run", "exec", "risky", "quiet"]}`, 0o600)
	w.must("trust")
	w.must("apply")
	const plain = "resolved-secret-value"
	if r := w.up1x(opts{stdin: plain}, "secret", "set", "plain"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	file := filepath.Join(t.TempDir(), "go")
	ran, followed := make(chan result, 1), make(chan result, 1)
	go func() {
		ran <- w.up1x(opts{}, "run", "m/m1", "quiet", "--with", "do=secret", "--with", "refs=[{secret: plain, key: value}]",
			"--with", "wait="+file, "--with", "lines=['the value is {v}', done]")
	}()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(file + ".started"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the Run never began")
		}
	}
	last := name(w.lastRun())
	go func() { followed <- w.up1x(opts{}, "logs", last, "--follow") }()
	// The follower asks at least once before the first line is there.
	time.Sleep(500 * time.Millisecond)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for what, ch := range map[string]chan result{"run": ran, "logs --follow": followed} {
		r := <-ch
		if r.code != 0 || r.stdout != "the value is ***\ndone\n" || strings.Contains(r.stdout+r.stderr, plain) {
			t.Errorf("%s = %d %q %q, want 0 and the lines with the value masked alone", what, r.code, r.stdout, r.stderr)
		}
	}
}

func TestAnApplyPrintsTheEndOfTheLogOfARunThatFailedAlone(t *testing.T) {
	t.Parallel()
	w := newFleet(t)
	var lines []string
	for i := range 30 {
		lines = append(lines, fmt.Sprintf("'line %02d.'", i))
	}
	lines = append(lines, `"evil \x1b[2J."`)
	w.fleet("m4: { size: 1, test: { do: secret, lines: [fine] } }", "m1: { size: 1, test: { do: secret, fail: boom, lines: ["+strings.Join(lines, ", ")+"] } }")
	r := w.up1x(opts{terminal: true}, "apply")
	if r.code != cli.ExitFailed || strings.Contains(r.stdout+r.stderr, "fine") || strings.Contains(r.stdout, "line ") {
		t.Errorf("apply = %d %q %q, want 1 and nothing of the Run that succeeded", r.code, r.stdout, r.stderr)
	}
	if strings.Count(r.stderr, "line ") != 19 || strings.Contains(r.stderr, "line 10.") || !strings.Contains(r.stderr, "line 11.\n") || strings.Contains(r.stderr, "\x1b") {
		t.Errorf("apply printed %q, want the last 20 lines without control characters", r.stderr)
	}
	_, last, _ := strings.Cut(r.stdout, "boom (FailedOnPurpose)\n      the whole log:  up1x logs ")
	if hint, _, ok := strings.Cut(last, "\n"); !ok || !strings.HasPrefix(w.must("logs", hint).stdout, "line 00.\n") {
		t.Errorf("apply printed %q, want the error and the command that prints the log", r.stdout)
	}
	// An agent is told the same.
	if r := w.up1x(opts{terminal: true, env: []string{"CLAUDECODE=1"}}, "run", "m/m1", "--with", "do=fail"); r.code != cli.ExitFailed || !strings.Contains(r.stderr, "\n  the whole log:  up1x logs ") {
		t.Errorf("run by an agent = %d %q, want where its log is", r.code, r.stderr)
	}
}

func TestTrustTellsThePersonAtATerminalWhatComesNext(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	if r := w.up1x(opts{terminal: true}, "trust"); r.code != 0 || !strings.HasSuffix(r.stderr, "next: up1x apply\n") {
		t.Errorf("trust = %d %q, want the next command", r.code, r.stderr)
	}
	if r := w.up1x(opts{}, "trust"); strings.Contains(r.stderr, "next:") {
		t.Errorf("trust without a terminal printed %q, want no hint", r.stderr)
	}
}

// lineWriter gives each line written to it to lines, which holds many.
type lineWriter struct {
	lines chan string
	rest  string
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.rest += string(p)
	for {
		line, rest, ok := strings.Cut(l.rest, "\n")
		if !ok {
			return len(p), nil
		}
		l.rest = rest
		l.lines <- line
	}
}

func TestTheOutputOfAnEphemeralRunIsPrintedWhileTheCommandWaitsForAnother(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	const machine = "pkgs/machines/defs/machine.yaml"
	hold := filepath.Join(t.TempDir(), "go")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n"+
		"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: a }\nspec: { test: { do: wait, file: "+hold+" } }\n"+
		"---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: b }\nspec: { logs: ephemeral, test: { do: secret, lines: [quick] } }\n", 0o600)
	def := strings.Replace(files()[machine], "size: { type: integer } } }", "size: { type: integer }, logs: { type: string }, test: { type: object, additionalProperties: true } } }", 1)
	w.write(machine, strings.Replace(def, "{ name: apply,", "{ name: apply, logsFrom: { path: spec.logs },", 1), 0o600)
	w.must("trust")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := w.command(ctx, opts{}, "apply", "-C", w.dir)
	out, errOut := &lineWriter{lines: make(chan string, 100)}, &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = out, errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	// The converge of a, which the command waits for first, goes on until the line
	// of b is there.
	timeout := time.After(time.Minute)
	for quick := false; !quick; {
		select {
		case line := <-out.lines:
			quick = line == "quick"
		case <-timeout:
			t.Error("the command printed nothing of b while a ran")
			quick = true
		case err := <-ended:
			t.Fatalf("apply ended with %v and %q before a did", err, errOut)
		}
	}
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Errorf("apply = %v %q", err, errOut)
	}
	close(out.lines)
	for line := range out.lines {
		if line == "quick" {
			t.Error("the command printed the line of b twice")
		}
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
	_, run, ok := strings.CutLast(r.stdout+r.stderr, "up1x approve ")
	if !ok {
		w.t.Fatalf("the command printed %q %q, want what approves the Run", r.stdout, r.stderr)
	}
	return w.fullRun(strings.Fields(run)[0])
}

// fullRun returns the name of the Run that a command calls id.
func (w *ws) fullRun(id string) string {
	w.t.Helper()
	var o struct{ Metadata struct{ Name string } }
	if err := json.Unmarshal([]byte(w.must("get", "run/"+id, "-o", "json").stdout), &o); err != nil {
		w.t.Fatal(err)
	}
	return o.Metadata.Name
}

func TestAnApprovalShowsWhatItIsAboutOnce(t *testing.T) {
	t.Parallel()
	for _, profile := range []string{"local", "serve"} {
		t.Run(profile, func(t *testing.T) {
			w := newWS(t)
			w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "name: shop }", "name: shop, profile: "+profile+" }\npolicies: [{ name: ops, kind: Machine, action: risky, approve: ops }]", 1), 0o600)
			w.must("trust")
			w.must("apply")
			shown := func(what, out string) {
				t.Helper()
				for _, want := range []string{"? machine/m1 risky needs your approval ", "\n  asked by   user:", "\n  runs       as you; cannot be undone\n", "\n  note       the plugin gives no preview of this action\n"} {
					if strings.Count(out, want) != 1 {
						t.Errorf("%s printed %q, want %q in it once", what, out, want)
					}
				}
			}
			r := w.up1x(opts{terminal: true, stdin: "y\n"}, "run", "machine/m1", "risky")
			if r.code != 0 || strings.Count(r.stderr, question) != 1 || strings.Index(r.stderr, "  note ") > strings.Index(r.stderr, question) {
				t.Errorf("a person on a terminal = %d %q %q, want the summary, then one question for the Policy and the default, and 0", r.code, r.stdout, r.stderr)
			}
			shown("the questions", r.stderr)
			shown("approve", w.must("approve", w.awaited(w.up1x(opts{}, "run", "machine/m1", "risky"))).stderr)

			// One no denies the Run, so nothing else is asked or answered.
			if r = w.up1x(opts{terminal: true, stdin: "n\ny\n"}, "run", "machine/m1", "risky"); r.code != cli.ExitDenied || strings.Count(r.stderr, question) != 1 {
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
	o := daemon.Options{Dir: w.dir, Entry: "up1x.yaml", Version: "1.0.0", Program: self, Keyring: secret.NoKeyring{}, Serve: true}
	if w.listen != "" {
		o.Listen = &daemon.ListenOptions{Addr: w.listen}
	}
	go func() {
		for {
			err := daemon.Run(ctx, o)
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
	loc, err := w.location()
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
	w.must("apply", "--save-only")
}

func TestAnAnswerThatDoesNotCountLeavesTheOthersToGive(t *testing.T) {
	w := newWSInProcess(t)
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
	r := w.up1x(opts{terminal: true, in: asWritten("y\n\n")}, "approve", agents)
	if r.code != cli.ExitAwaiting || !strings.Contains(r.stderr, "NotAsked") || strings.Count(r.stderr, question) != 1 {
		t.Errorf("approve = %d %q %q, want the refusal told, one question about the other, and 4", r.code, r.stdout, r.stderr)
	}
	if got := w.must("get", "inputs", "-o", "json").stdout; strings.Count(got, `"phase":"Satisfied"`) != 1 {
		t.Errorf("the Inputs are %s, want the second answered", got)
	}
	// Nothing is left for the caller: the first refusal fails the command.
	if r = w.up1x(opts{}, "approve", agents); r.code != cli.ExitDenied || !strings.Contains(r.stderr, "NotAsked") {
		t.Errorf("approve again = %d %q %q, want 3", r.code, r.stdout, r.stderr)
	}

	// At a terminal, run asks nothing that is someone else's to answer: a mere
	// Enter would have denied the Run.
	r = w.up1x(opts{terminal: true, in: asWritten("\n")}, "run", "machine/m1", "run")
	if theirs := w.awaited(r); r.code != cli.ExitAwaiting || strings.Contains(r.stderr, question) || phase(theirs) != "AwaitingInput" {
		t.Errorf("run = %d %q %q, want no question, 4 and the Run waiting", r.code, r.stdout, r.stderr)
	}

	// The question comes once, though the quorum leaves the Input Pending.
	r = w.up1x(opts{terminal: true, in: asWritten("y\n\n")}, "run", "machine/m1", "exec")
	mine := w.awaited(r)
	if strings.Count(r.stderr, question) != 1 {
		t.Errorf("run printed %q, want one question", r.stderr)
	}
	if r = w.up1x(opts{terminal: true, in: asWritten("\n")}, "approve", mine); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "AlreadyApproved") || strings.Contains(r.stderr, question) {
		t.Errorf("a second approval = %d %q %q, want the refusal and 2", r.code, r.stdout, r.stderr)
	}
	other := w.awaited(w.up1x(opts{}, "run", "machine/m1", "exec"))
	if r = w.up1x(opts{terminal: true, in: asWritten("y\n\n")}, "approve", other); r.code != cli.ExitAwaiting || strings.Count(r.stderr, question) != 1 {
		t.Errorf("approve = %d %q %q, want no second question about what it answered, and 4", r.code, r.stdout, r.stderr)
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
	t.Parallel()
	w := newWS(t)
	if r := w.up1x(opts{}, "apply", "--layer", "a", "--layer", "b"); r.code != cli.ExitUsage {
		t.Errorf("--layer twice = %d, want 2", r.code)
	}
}

func TestDevelopmentModeIsWarnedEverywhere(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	cfg := filepath.Join(w.home(), ".up1x")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "config.yaml"), []byte("dev: { officialSources: ["+w.dir+"] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const warning = " official plugin development mode is on "
	if r := w.up1x(opts{}, "doctor"); !strings.Contains(r.stdout, "\n!"+warning) || !strings.Contains("\n"+r.stderr, "\nwarning:"+warning) {
		t.Errorf("doctor = %q %q, want the warning in both", r.stdout, r.stderr)
	}
	if r := w.up1x(opts{}, "trust"); !strings.Contains(r.stderr, "development mode") {
		t.Errorf("trust stderr = %q, want the warning", r.stderr)
	}
}

func TestApplyNeedsTrustWithoutATerminal(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.gitPackage("blog", "1.0.0")
	w.list(blog)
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
// of version, and returns its commit. more is what its file has besides.
func (w *ws) gitPackage(name, version string, more ...string) string {
	w.t.Helper()
	dir := filepath.Join(w.home(), "host", "acme", name)
	config := "[user]\n\tname = Test\n\temail = test@example.com\n" +
		"[url \"file://" + filepath.Dir(filepath.Dir(dir)) + "/\"]\n\tinsteadOf = https://github.com/\n"
	if err := os.WriteFile(filepath.Join(w.home(), ".gitconfig"), []byte(config), 0o600); err != nil {
		w.t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "up1x-package.yaml"), []byte("package: { name: "+name+", version: "+version+" }\n"+strings.Join(more, "")), 0o600); err != nil {
		w.t.Fatal(err)
	}
	var out []byte
	for _, args := range [][]string{{"init", "--quiet", "--initial-branch=main"}, {"add", "--all"}, {"commit", "--quiet", "--message=first"}, {"tag", "v" + version}, {"rev-parse", "HEAD"}} {
		cmd := exec.CommandContext(w.t.Context(), "git", args...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "HOME="+w.home())
		var err error
		if out, err = cmd.CombinedOutput(); err != nil {
			w.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return strings.TrimSpace(string(out))
}

// blog is a Package from git that gitPackage made, for the entry file.
const blog = "github.com/acme/blog@^1"

// list makes the entry file list the Packages items besides the local one.
func (w *ws) list(items ...string) {
	w.t.Helper()
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", "["+strings.Join(append([]string{"./pkgs/machines"}, items...), ", ")+"]", 1), 0o600)
}

func TestAPackageFromGitOnTheCommandLine(t *testing.T) {
	t.Parallel()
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
	if err := os.RemoveAll(filepath.Join(w.home(), ".up1x", "cache")); err != nil {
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
	w := newWSInProcess(t)
	w.must("trust")
	w.gitPackage("blog", "1.0.0")
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", `[./pkgs/machines, "git+https://github.com/acme/blog@main"]`, 1), 0o600)
	// The branch moves when the question is asked: the answer is for the
	// table before.
	repo := filepath.Join(w.home(), "host", "acme", "blog")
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
	repo = filepath.Join(w.home(), "host", "acme", "more")
	if r := w.up1x(opts{terminal: true, in: io.LimitReader(move, 2)}, "apply"); r.code != cli.ExitFailed || strings.Contains(r.stdout, "nothing to change") {
		t.Errorf("apply with one answer = %d %q, want 1", r.code, r.stdout)
	}
}

// readFunc is a reader that is a function.
type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func TestBuildingAPackageIsNotSupportedYet(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	for _, cmd := range []string{"apply", "trust"} {
		if r := w.up1x(opts{}, cmd, "--build"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "--build is not supported yet") {
			t.Errorf("%s --build = %d %q, want 2 and that it is not supported yet", cmd, r.code, r.stderr)
		}
	}
}

func TestPackageBuildWritesAReleaseWithoutAWorkspace(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.env = append(w.env, "UP1X_FILE=missing.yaml")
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
	t.Parallel()
	w := applied(t)
	r := w.up1x(opts{}, "doctor")
	if !strings.Contains(r.stdout, "kernel 1.0.0 runs") {
		t.Errorf("doctor = %q, want the running kernel", r.stdout)
	}
}

func TestRunRetryRetriesARunThatFailed(t *testing.T) {
	t.Parallel()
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

func TestARunIsPrintedAloneOnStandardOutputAsAskedFor(t *testing.T) {
	t.Parallel()
	w := applied(t)
	read := func(r result, format string) (name, phase string) {
		t.Helper()
		var o map[string]any
		var err error
		if format == "json" {
			err = json.Unmarshal([]byte(r.stdout), &o)
		} else {
			err = yaml.Unmarshal([]byte(r.stdout), &o)
		}
		if err != nil {
			t.Fatalf("stdout = %q, %v; want one Run in %s", r.stdout, err, format)
		}
		if format == "json" {
			wantOutput(t, "run", r.stdout)
		}
		name, _ = o["run"].(string)
		phase, _ = o["phase"].(string)
		return name, phase
	}
	var failed string
	for _, tc := range []struct {
		args  []string
		code  int
		phase string
	}{
		{[]string{"run"}, 0, "Succeeded"},
		{[]string{"run", "--with", "do=fail"}, cli.ExitFailed, "Failed"},
		{[]string{"risky"}, cli.ExitAwaiting, "AwaitingInput"},
	} {
		r := w.up1x(opts{}, append([]string{"run", "machine/m1", "-o", "json"}, tc.args...)...)
		name, phase := read(r, "json")
		if r.code != tc.code || phase != tc.phase || r.stderr != "" {
			t.Errorf("run %v = %d, a Run that is %s, stderr %q; want %d and %s", tc.args, r.code, phase, r.stderr, tc.code, tc.phase)
		}
		if phase == "Failed" {
			failed = name
		}
	}
	r := w.up1x(opts{}, "run", "retry", failed, "-o", "yaml")
	if name, phase := read(r, "yaml"); r.code != cli.ExitFailed || phase != "Failed" || name == failed {
		t.Errorf("retry = %d, the Run %s that is %s, want another that failed", r.code, name, phase)
	}
	for _, args := range [][]string{{"store", "fork"}, {"init"}, {"secret", "set", "db"}, {"workspace", "remove"}} {
		if r := w.up1x(opts{}, append(args, "-o", "json")...); r.code != cli.ExitUsage || !strings.Contains(r.stdout, "-o") {
			t.Errorf("up1x %s -o json = %d %q, want it refused", strings.Join(args, " "), r.code, r.stderr)
		}
	}
}

func TestRunsThatTakeMoreThanAPageAreAllListed(t *testing.T) {
	t.Parallel()
	w := applied(t)
	if r := w.up1x(opts{}, "run", "machine/m1", "--with", "do=fail"); r.code != cli.ExitFailed {
		t.Fatalf("run that fails = %d %q", r.code, r.stderr)
	}
	w.stopKernel()
	s, _ := w.openStore()
	before, step := 0, ""
	const more = 4 // Three have 3 MiB each, which is more than a page of 8 MiB.
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run})
		if err != nil {
			return err
		}
		before = len(page.Items)
		i := slices.IndexFunc(page.Items, func(r store.Record) bool { return r.Object.Status["phase"] == "Failed" })
		if i < 0 {
			return errors.New("no Run failed")
		}
		rec := page.Items[i]
		rec.Object.Status = maps.Clone(rec.Object.Status)
		rec.Object.Status["error"] = map[string]any{"reason": "Long", "message": strings.Repeat("x", 3<<20)}
		for i := range more {
			if i == more-1 {
				// On the last page, for what a watch leaves out.
				rec.Object.Status = map[string]any{"phase": "Failed"}
				rec.Object.Metadata.Labels = map[string]string{"up1x.dev/child-of": rec.Object.Metadata.Name}
			}
			step = ids.New()
			rec.Object.Metadata.Name, rec.Object.Metadata.UID, rec.Object.Metadata.ResourceVersion = step, "", ""
			if _, err := tx.Create(t.Context(), rec, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err = errors.Join(err, s.Close()); err != nil {
		t.Fatal(err)
	}
	var list struct{ Items []any }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil || len(list.Items) != before+more {
		t.Errorf("%d Runs, %v; want %d", len(list.Items), err, before+more)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	watch := w.command(ctx, opts{}, "get", "-C", w.dir, "runs", "-w")
	out, err := watch.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := watch.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(out)
	if head, err := lines.ReadString('\n'); err != nil || !strings.HasPrefix(head, "EVENT") {
		t.Fatalf("get runs -w starts with %q, %v", head, err)
	}
	// The event of its deletion does not say that it was a step: the list did.
	w.must("delete", "run/"+step)
	w.must("run", "machine/m1")
	if line, err := lines.ReadString('\n'); err != nil || !strings.HasPrefix(line, "ADDED") {
		t.Errorf("get runs -w goes on with %q, %v; want the new Run, and nothing of the step", line, err)
	}
	cancel()
	_ = watch.Wait()
}

func TestAnApplyThatNeedsAConfirmationIsAUsageErrorWithoutATerminal(t *testing.T) {
	t.Parallel()
	w := applied(t)
	w.gitPackage("blog", "1.0.0")
	w.list(blog)
	if r := w.up1x(opts{}, "apply"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "need a confirmation") {
		t.Errorf("apply = %d %q %q, want 2 and the confirmation it needs", r.code, r.stdout, r.stderr)
	}
}

func TestAdoptTakesOverAMachineThatAnotherStoreMarked(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	mark := filepath.Join(w.dir, "resource")
	w.write("resource", "other-store", 0o600)
	fs := files()
	const def = "pkgs/machines/defs/machine.yaml"
	d := strings.Replace(fs[def], "converge: apply, delete: remove }", "converge: apply, delete: remove, adopt: adopt }", 1)
	d = strings.Replace(d, "properties: { size: { type: integer } }", "properties: { size: { type: integer }, test: { type: object, additionalProperties: true } }", 1)
	w.write(def, d+"    - { name: adopt, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false } }\n", 0o600)
	w.write("up1x.yaml", strings.Replace(fs["up1x.yaml"], "spec: { size: 1 }", "spec: { size: 1, test: { do: mark, file: "+mark+" } }", 1), 0o600)
	cfg, _ := json.Marshal(map[string]any{"kinds": []string{"Machine"}, "actions": []string{"apply", "remove", "run", "exec", "risky", "adopt"}})
	w.write("pkgs/machines/bin/plugin.json", string(cfg), 0o600)
	w.must("trust")
	if r := w.up1x(opts{}, "apply"); r.code == 0 || !strings.Contains(r.stdout, "(ScopeConflict)") {
		t.Fatalf("apply of a resource of another Store = %d %q, want the Conflict", r.code, r.stdout)
	}
	if r := w.up1x(opts{}, "adopt"); r.code != cli.ExitUsage {
		t.Errorf("adopt of nothing = %d, want 2", r.code)
	}
	if r := w.must("adopt", "machine/m1"); !strings.Contains(r.stdout, "✓ machine/m1 adopt") {
		t.Errorf("adopt = %q, want the Run Succeeded", r.stdout)
	}
	var m struct {
		Status map[string]any `json:"status"`
	}
	// The outcome of the Run goes into the Machine just after it ends.
	for deadline := time.Now().Add(time.Minute); m.Status["ownership"] == nil && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := json.Unmarshal([]byte(w.must("get", "machine/m1", "-o", "json").stdout), &m); err != nil {
			t.Fatal(err)
		}
	}
	if m.Status["ownership"] != "adopted" {
		t.Errorf("status = %v, want ownership adopted", m.Status)
	}
	if r := w.must("apply"); !strings.Contains(r.stdout, "✓ machine/m1 apply") {
		t.Errorf("apply after the adopt = %q, want the converge Succeeded", r.stdout)
	}
	r := w.must("adopt", "machine/m1", "-o", "json")
	wantOutput(t, "changes", r.stdout)
	if !strings.Contains(r.stdout, `"action":"adopt"`) || !strings.Contains(r.stdout, `"phase":"Succeeded"`) || !strings.Contains(r.stdout, `"changes":[]`) {
		t.Errorf("adopt -o json = %s, want its Run", r.stdout)
	}
	if r := w.must("adopt", "--from-scope", "other-store"); !strings.Contains(r.stdout, "✓ machine/m1 adopt") {
		t.Errorf("adopt --from-scope of a resource already ours = %q, want Succeeded", r.stdout)
	}
}

// crews is what the file of a Package has besides its name, with a kind whose
// objects each have a Machine.
const crews = "---\napiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: crews.crews.example.com }\nspec:\n" +
	"  group: crews.example.com\n  names: { kind: Crew, plural: crews }\n  owner: { compose: true }\n" +
	"  versions: [{ name: v1, schema: { spec: { type: object, properties: { size: { type: integer } } } } }]\n" +
	"  compose: [{ id: m, template: { apiVersion: machines.example.com/v1, kind: Machine, spec: { size: \"${self.spec.size}\" } } }]\n" +
	"  actions: [{ name: go, steps: [{ name: a, target: compose/m, action: run }] }]\n"

func TestALockUpdateOnTheCommandLine(t *testing.T) {
	t.Parallel()
	w := newWS(t)
	w.gitPackage("crews", "1.0.0", crews)
	w.list("github.com/acme/crews@^1")
	data, err := os.ReadFile(filepath.Join(w.dir, "up1x.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", string(data)+"---\napiVersion: crews.example.com/v1\nkind: Crew\nmetadata: { name: c1 }\nspec: { size: 1 }\n", 0o600)
	w.must("trust")
	w.must("apply")
	lock := func() string {
		data, err := os.ReadFile(filepath.Join(w.dir, "up1x.lock"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	before := lock()
	if r := w.must("lock", "update"); r.stdout != "✓ nothing to change in 3 objects\n" {
		t.Errorf("lock update without changes = %q", r.stdout)
	}
	w.gitPackage("crews", "1.1.0", strings.NewReplacer("size: { type: integer }", "size: { type: integer }, color: { type: string, default: red }",
		"size: \"${self.spec.size}\"", "size: 5", "action: run", "action: risky").Replace(crews))

	r := w.up1x(opts{}, "lock", "update")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "lock update in a terminal") {
		t.Errorf("lock update without a terminal = %d %q, want 2 and where to run it", r.code, r.stderr)
	}
	for _, want := range []string{
		`version changes from "1.0.0" to "1.1.0"`, "  was: 1.0.0\n",
		"action go: write, irreversible, not idempotent, no dry run, user (was write, reversible, idempotent, no dry run, user)",
		"  ~ crew/c1\n", `      color: (not set) -> "red"`, "run converge: write, reversible,",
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
		if r := w.up1x(opts{}, args...); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "up1x lock") {
			t.Errorf("%v = %d %q, want 2 and which command it is", args, r.code, r.stderr)
		}
	}
	if r := w.up1x(opts{terminal: true, stdin: "n\n", env: []string{"TERM=xterm", "NO_COLOR="}}, "lock", "update", "-o", "json"); r.code != cli.ExitUsage || r.stderr != "" || !strings.Contains(r.stdout, `"lockChanges"`) || lock() != before {
		t.Errorf("lock update -o json = %d %q %q, want the plan in the error and no question", r.code, r.stdout, r.stderr)
	}
	if r := w.up1x(opts{terminal: true, stdin: "y\n"}, "lock", "update", "--save-only"); r.code != 0 || !strings.Contains(r.stdout, "up1x.lock is updated") || !strings.Contains(lock(), "version: 1.1.0") {
		t.Errorf("lock update = %d %q %q, want the new version in the lock", r.code, r.stdout, r.stderr)
	}
}

func TestALockUpdateAsksAgainWhenAVersionComesWhileItIsRead(t *testing.T) {
	w := newWSInProcess(t)
	w.gitPackage("blog", "1.0.0")
	w.write("up1x.yaml", strings.Replace(files()["up1x.yaml"], "[./pkgs/machines]", `[./pkgs/machines, "git+https://github.com/acme/blog@main"]`, 1), 0o600)
	w.must("trust")
	w.must("apply")
	repo := filepath.Join(w.home(), "host", "acme", "blog")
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
