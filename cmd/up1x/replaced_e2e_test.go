package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/jsonrpc"
)

// changed builds the up1x of the version nextVersion whose Triggers have another field,
// whose Commands have no workdir and whose plugin http may read the environment.
var changed = sync.OnceValues(func() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return "", err
	}
	dir := filepath.Join(filepath.Dir(built.next), "changed")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	overlay := map[string]map[string]string{"Replace": {}}
	for i, c := range []struct{ file, old, with string }{
		{"plugins/events/defs/trigger.yaml", "            suspend:\n", "            note: { type: string, default: none }\n            suspend:\n"},
		{"plugins/exec/defs/command.yaml", "            workdir:\n", "            folder:\n"},
		{"plugins/http/up1x-package.yaml", "permissions: [", "permissions: [host-env, "},
	} {
		name := filepath.Join(root, filepath.FromSlash(c.file))
		data, err := os.ReadFile(name)
		if err != nil {
			return "", err
		}
		if !strings.Contains(string(data), c.old) {
			return "", fmt.Errorf("%s has no %q", c.file, c.old)
		}
		to := filepath.Join(dir, fmt.Sprintf("%d.yaml", i))
		if err := os.WriteFile(to, []byte(strings.Replace(string(data), c.old, c.with, 1)), 0o600); err != nil {
			return "", err
		}
		overlay["Replace"][name] = to
	}
	data, err := json.Marshal(overlay)
	if err != nil {
		return "", err
	}
	list, out := filepath.Join(dir, "overlay.json"), filepath.Join(dir, "up1x")
	if err := os.WriteFile(list, data, 0o600); err != nil {
		return "", err
	}
	cmd := exec.Command("go", "build", "-tags", "nokeyring", "-overlay", list,
		"-ldflags", "-X main.version="+nextVersion+" -X main.commit="+builtCommit, "-o", out, "./cmd/up1x")
	cmd.Dir = root
	if text, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w\n%s", err, text)
	}
	return out, nil
})

func changedUp1x(t *testing.T) string {
	t.Helper()
	p, err := changed()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ticks counts the Runs of command/tick that succeeded.
func (w *world) ticks() int {
	return len(slices.DeleteFunc(w.runsOf("tick", "run"), func(r map[string]any) bool { return phaseOf(r) != "Succeeded" }))
}

const tickEntry = "up1x: 1\nproject: { name: shop }\ncommands: { tick: { argv: [echo, tick] } }\n" +
	"policies: [{ name: tick-runs-freely, kind: Command, action: run, allow: true }]\n"

func TestATriggerGoesOnWithAnotherUp1xWithoutAnApply(t *testing.T) {
	t.Parallel()
	next := changedUp1x(t)
	w := newWorld(t)
	w.write("up1x.yaml", tickEntry+"sources: { often: { type: cron, schedule: \"* * * * * *\", timezone: UTC } }\n"+
		"triggers: { often: { source: source/often, run: [{ target: command/tick, action: run }] } }\n")
	w.must("apply")
	if !eventually(func() bool { return w.ticks() > 0 }) {
		t.Fatal("the Trigger runs nothing")
	}
	w.stopKernel()
	w.program = next
	// Any command starts the kernel of the new program.
	before := w.ticks()
	if !eventually(func() bool { return w.ticks() > before }) {
		t.Errorf("the Trigger ran %d times, want it to go on after %d; status: %s", w.ticks(), before, w.must("status").stdout)
	}
	if out := w.must("get", "trigger/often", "-o", "json", "--rendered").stdout; !strings.Contains(out, `"note":"none"`) {
		t.Errorf("the rendered Trigger is %s, want the default of the new up1x", out)
	}
	if out := w.must("workspace", "list").stdout; strings.Contains(out, "does not load") {
		t.Errorf("workspace list = %q, want it loaded", out)
	}
}

func TestAWorkspaceThatDoesNotFitAnotherUp1xSaysSoAndGoesOnWithTheOldOne(t *testing.T) {
	t.Parallel()
	next := changedUp1x(t)
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands: { tidy: { argv: [echo, tidied], workdir: . } }\n")
	w.must("apply")
	w.stopKernel()
	w.program = next
	want := []string{"workdir", builtVersion, nextVersion, "run up1x apply", "install up1x " + builtVersion + " again"}
	for _, args := range [][]string{{"run", "tidy"}, {"status"}, {"doctor"}} {
		r := w.up1x(nil, args...)
		for _, text := range want {
			if !strings.Contains(r.stdout+r.stderr, text) {
				t.Errorf("up1x %v = %d %q %q, want it to say %q", args, r.code, r.stdout, r.stderr, text)
			}
		}
	}
	if !eventually(func() bool {
		out := w.must("workspace", "list").stdout
		return strings.Contains(out, "shop") && strings.Contains(out, "does not load")
	}) {
		t.Errorf("workspace list = %q, want shop marked", w.must("workspace", "list").stdout)
	}
	// The version before goes on at once.
	w.stopKernel()
	w.program = built.up1x
	if r := w.must("run", "tidy"); r.stdout != "tidied\n" {
		t.Errorf("run tidy = %q %q, want its output", r.stdout, r.stderr)
	}
	// So does the new one, once the files fit it.
	w.program = next
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands: { tidy: { argv: [echo, tidied] } }\n")
	w.must("apply")
	w.must("run", "tidy")
}

func TestARunOfTheKernelBeforeEndsWhenACommandOfTheNewUp1xReplacesIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	gate := filepath.Join(t.TempDir(), "gate")
	entry := "up1x: 1\nproject: { name: shop }\ncommands:\n" +
		"  slow: { script: 'touch " + gate + ".started; while [ ! -e " + gate + " ]; do sleep 0.1; done; echo slow is done' }\n" +
		"  asks: { argv: [echo, asked] }\n" +
		"policies: [{ name: ask, kind: Command, action: run, when: \"object.metadata.name == 'asks'\", approve: owner }]\n"
	w.program = filepath.Join(t.TempDir(), "up1x")
	copyFile(t, built.up1x, w.program, 0o700)
	w.write("up1x.yaml", entry)
	w.must("apply")
	awaits := awaited(t, w.up1x(nil, "run", "asks"))

	var out strings.Builder
	slow := exec.CommandContext(t.Context(), w.program, "run", "slow")
	slow.Dir, slow.Env, slow.Stdout, slow.Stderr = w.ws, w.env, &out, &out
	if err := slow.Start(); err != nil {
		t.Fatal(err)
	}
	if !eventually(func() bool { _, err := os.Stat(gate + ".started"); return err == nil }) {
		t.Fatal("the Command does not run")
	}
	w.replaceProgram()
	time.AfterFunc(2*time.Second, func() { _ = os.WriteFile(gate, nil, 0o600) })
	// The next command waits for the Run, and is answered by a kernel of its own version.
	w.must("status")
	if !w.serves(nextVersion)() {
		t.Error("the kernel is not that of the new up1x")
	}
	if err := slow.Wait(); err != nil || !strings.Contains(out.String(), "slow is done") {
		t.Errorf("run slow = %v %q, want its output", err, out.String())
	}
	if runs := w.runsOf("slow", "run"); len(runs) != 1 || phaseOf(runs[0]) != "Succeeded" {
		t.Errorf("Runs of slow = %v, want one that succeeded", runs)
	}
	if st := w.runStatus(awaits); st["phase"] != "AwaitingInput" {
		data, _ := json.Marshal(st)
		t.Errorf("the Run that awaits an approval is %s", data)
	}
	w.write("up1x.yaml", entry)
	w.must("apply")
	if r := w.up1x(nil, "run", "asks"); r.code != 4 {
		t.Errorf("run asks = %d %q, want it to ask again", r.code, r.stderr)
	}
}

// asService returns what starts the kernel as a service manager does, and the codes that
// each kernel exits with, by which such a manager starts the next.
func (w *world) asService() (codes chan int, start func()) {
	codes = make(chan int, 10)
	return codes, func() {
		cmd := exec.CommandContext(context.WithoutCancel(w.t.Context()), w.program, "kernel", "--service")
		cmd.Dir, cmd.Env = w.ws, w.env
		w.startService(cmd, codes)
	}
}

// startService starts cmd, a kernel as a service manager runs it, and sends the code that
// it exits with to codes. It ends with the test.
func (w *world) startService(cmd *exec.Cmd, codes chan<- int) {
	w.t.Helper()
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = cmd.Wait()
		codes <- cmd.ProcessState.ExitCode()
	}()
	w.t.Cleanup(func() {
		// A test that stopped midway may leave it before it can be asked to stop, or with
		// a Run that never ends.
		if !w.t.Failed() {
			w.stopKernel()
		}
		_ = cmd.Process.Kill()
		<-ended
	})
}

// serves returns what reports that a kernel of version runs.
func (w *world) serves(version string) func() bool {
	return func() bool {
		loc, err := w.location()
		if err != nil {
			return false
		}
		in, ok, _ := daemon.ReadInfo(loc.Dir)
		return ok && in.Version == version
	}
}

// replaceProgram puts built.next in the place of the program of w.
func (w *world) replaceProgram() {
	w.t.Helper()
	copyFile(w.t, built.next, w.program+".new", 0o700)
	if err := os.Rename(w.program+".new", w.program); err != nil {
		w.t.Fatal(err)
	}
}

func TestAKernelServiceEndsForItsSuccessorThoughTheCommandGaveUp(t *testing.T) {
	t.Parallel()
	for name, pluginFirst := range map[string]bool{"the command asks alone": false, "a plugin asks before the command": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.program = filepath.Join(t.TempDir(), "up1x")
			copyFile(t, built.up1x, w.program, 0o700)
			s, _ := itemServer(t)
			gate := filepath.Join(t.TempDir(), "gate")
			w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\nhttpapis: { items: { baseURL: \""+s.URL+"\" } }\n"+
				"commands: { slow: { argv: [sh, -c, 'touch "+gate+".started; while [ ! -e "+gate+" ]; do sleep 0.1; done'] } }\n")
			w.must("apply")
			w.stopKernel()
			codes, start := w.asService()
			start()
			if !eventually(w.serves(builtVersion)) {
				t.Fatal("the kernel does not start")
			}
			// command runs a command of program, that a person gives up on.
			command := func(program string, args ...string) *exec.Cmd {
				cmd := exec.CommandContext(t.Context(), program, args...)
				cmd.Dir, cmd.Env = w.ws, w.env
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				return cmd
			}
			slow := command(built.up1x, "run", "slow")
			if !eventually(func() bool { _, err := os.Stat(gate + ".started"); return err == nil }) {
				t.Fatal("the Command does not run")
			}
			w.replaceProgram()
			stopping := func() bool {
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
				// Until then, each starts the plugin http unless it runs.
				err = c.Call(t.Context(), api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "http.up1x.dev/v1alpha1", Kind: "HttpApi", Name: "items"}, Action: "head"}, nil)
				je, ok := errors.AsType[*jsonrpc.Error](err)
				return ok && je.Reason() == api.ReasonStopping
			}
			if pluginFirst && !eventually(stopping) {
				t.Fatal("the plugin of the new program does not make the kernel stop")
			}
			status := command(w.program, "status")
			if !eventually(stopping) {
				t.Fatal("the command does not make the kernel stop")
			}
			// Its request is answered at once, and it waits from then on.
			time.Sleep(500 * time.Millisecond)
			_ = status.Process.Kill()
			_ = status.Wait()
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if code := <-codes; code != cli.ExitReplaced {
				t.Errorf("the kernel ended with %d, want %d", code, cli.ExitReplaced)
			}
			_ = slow.Wait()
		})
	}
}

func TestAnUp1xReplacedUnderAKernelServiceTakesOverByItself(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.program = filepath.Join(t.TempDir(), "up1x")
	copyFile(t, built.up1x, w.program, 0o700)
	seen := filepath.Join(t.TempDir(), "seen")
	w.write("up1x.yaml", tickEntry+"sources: { seen: { type: file, path: \""+seen+"\" } }\n"+
		"triggers: { seen: { source: source/seen, run: [{ target: command/tick, action: run }] } }\n")
	w.must("apply")
	w.stopKernel()

	codes, start := w.asService()
	start()
	if !eventually(w.serves(builtVersion)) {
		t.Fatal("the kernel does not start")
	}
	// The plugin of the Trigger runs, and that of the Command does not.
	if !eventually(func() bool { return w.readyReason("plugin/events") == "True Started" }) {
		t.Fatalf("the plugin events is %v", w.object("plugin/events")["status"])
	}
	w.replaceProgram()
	if err := os.WriteFile(seen, []byte("now"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := <-codes; code != cli.ExitReplaced {
		t.Fatalf("the kernel ended with %d, want %d", code, cli.ExitReplaced)
	}
	start()
	if !eventually(w.serves(nextVersion)) {
		t.Fatal("the kernel of the new program does not start")
	}
	if !eventually(func() bool { return w.ticks() == 1 }) {
		t.Errorf("Runs = %v, want one that succeeded", w.runsOf("tick", "run"))
	}
	if runs := w.runsOf("tick", "run"); len(runs) != 1 || runs[0]["status"].(map[string]any)["attempt"] != 1.0 {
		t.Errorf("Runs = %v, want one with one attempt", runs)
	}
	// Asked to stop, it ends without a failure.
	w.stopKernel()
	if code := <-codes; code != 0 {
		t.Errorf("the kernel that was asked to stop ended with %d, want 0", code)
	}
}

func TestAServerWaitsForItsOwnerToAgreeToWhatAnotherUp1xMayMore(t *testing.T) {
	t.Parallel()
	next := changedUp1x(t)
	w := newWorld(t)
	w.write("up1x.yaml", tickEntry)
	_, stop := w.server()
	w.must("apply")
	<-stop()
	w.program = next
	w.server()
	if r := w.up1x(nil, "run", "tick"); r.code == 0 || !strings.Contains(r.stderr, "the plugin http the permissions host-env") {
		t.Errorf("run = %d %q %q, want the new permission", r.code, r.stdout, r.stderr)
	}
	w.must("apply")
	w.must("run", "tick")
	if out := w.must("audit", "export").stdout; !strings.Contains(out, `"permissions":{"http":["host-env"]}`) {
		t.Errorf("the audit log is %q, want the permission that the owner agreed to", out)
	}
	if _, err := os.Stat(filepath.Join(w.ws, "up1x.lock")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("up1x.lock: %v, want none", err)
	}
}
