package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/plugins"
)

// ofEveryPlugin returns the entry file of a workspace with a kind of each plugin of
// up1x, that lists no Package. api is the URL of the web API that it reads.
func ofEveryPlugin(api string) string {
	return "up1x: 1\nproject: { name: all }\n" +
		"commands:\n  hello: { argv: [echo, hello] }\n  tick: { argv: [echo, tick] }\n" +
		"services:\n  web: { backend: process, command: [/bin/sleep, \"3600\"] }\n" +
		"sources:\n  often: { type: cron, schedule: \"* * * * * *\", timezone: UTC }\n" +
		"triggers:\n  often: { source: source/often, run: [{ target: command/tick, action: run }] }\n" +
		"workflows:\n  both: { steps: [{ name: hello, target: command/hello, action: run }] }\n" +
		"httpapis:\n  items: { baseURL: \"" + api + "\" }\n" +
		"policies:\n  - { name: tick-runs-freely, kind: Command, action: run, when: \"object.metadata.name == 'tick'\", allow: true }\n"
}

// runsEveryPlugin applies a workspace of ofEveryPlugin and has each plugin do what it is for.
func runsEveryPlugin(t *testing.T, w *world) {
	t.Helper()
	s, _ := itemServer(t)
	w.write("up1x.yaml", ofEveryPlugin(s.URL))
	// Without a login shell, the kernel takes the PATH from here: it has what the Commands
	// run, and no git. A request to another machine goes to a proxy that tells of it.
	bin := t.TempDir()
	echo, err := exec.LookPath("echo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(echo, filepath.Join(bin, "echo")); err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		t.Errorf("%s %s went to the network", r.Method, r.Host)
		rw.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	w.config("env: { allow: [HTTPS_PROXY, HTTP_PROXY] }\n")
	w.env = append(w.env, "SHELL=", "PATH="+bin, "HTTPS_PROXY="+proxy.URL, "HTTP_PROXY="+proxy.URL)
	w.must("apply")
	if r := w.must("run", "hello"); r.stdout != "hello\n" {
		t.Errorf("run hello = %q %q, want its output", r.stdout, r.stderr)
	}
	if !eventually(func() bool { return w.readyReason("service/web") == "True Running" }) {
		t.Errorf("status = %v, want Ready", w.object("service/web")["status"])
	}
	w.must("run", "workflow/both")
	if r := w.must("run", "httpapi/items", "get", "--with", "path=/items/1"); !strings.Contains(r.stdout, "name: pen") {
		t.Errorf("get = %q %q, want the item", r.stdout, r.stderr)
	}
	if !eventually(func() bool {
		runs := w.runsOf("tick", "run")
		return len(runs) > 0 && slices.ContainsFunc(runs, func(r map[string]any) bool { return phaseOf(r) == "Succeeded" })
	}) {
		t.Errorf("Runs of the Trigger = %v, want one that succeeded", w.runsOf("tick", "run"))
	}
}

func TestEveryPluginOfUp1xRunsWithoutPackagesANetworkOrGit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	runsEveryPlugin(t, w)
	if out := w.must("get", "packages").stdout; strings.Count(out, "built-in") != len(plugins.All()) {
		t.Errorf("get packages =\n%s\nwant each with the source built-in", out)
	}
}

// TestTheReleasedUp1xRunsEveryPlugin runs the program in the archive for this system in
// the folder UP1X_TEST_DIST, as make dist wrote it.
func TestTheReleasedUp1xRunsEveryPlugin(t *testing.T) {
	t.Parallel()
	dist := os.Getenv("UP1X_TEST_DIST")
	if dist == "" {
		t.Skip("UP1X_TEST_DIST does not name the folder that make dist wrote to")
	}
	archives, err := filepath.Glob(filepath.Join(dist, "up1x_*_"+runtime.GOOS+"_"+runtime.GOARCH+".tar.gz"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("%s has the archives %v for this system, %v; want one", dist, archives, err)
	}
	w := newWorld(t)
	dir := t.TempDir()
	if out, err := exec.CommandContext(t.Context(), "tar", "-xzf", archives[0], "-C", dir, "up1x").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v\n%s", err, out)
	}
	w.program = filepath.Join(dir, "up1x")
	runsEveryPlugin(t, w)
}

func TestAPluginOfUp1xThatNothingUsesNeverStarts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: empty }\n")
	w.must("apply")
	var list struct {
		Items []struct {
			Metadata struct{ Name string }
			Status   struct{ Conditions []struct{ Type string } }
		}
	}
	if err := json.Unmarshal([]byte(w.must("get", "plugins", "-o", "json").stdout), &list); err != nil {
		t.Fatal(err)
	}
	var started []string
	for _, p := range list.Items {
		for _, c := range p.Status.Conditions {
			if c.Type == "Ready" {
				started = append(started, p.Metadata.Name)
			}
		}
	}
	if len(list.Items) != len(plugins.All()) || !slices.Equal(started, []string{"exec"}) {
		t.Errorf("of %d plugins, %v started; want exec alone, for the probe of host/local", len(list.Items), started)
	}
	if n := w.runs(); n != 1 {
		t.Errorf("Runs = %d, want the probe alone", n)
	}
}

func TestAPluginOfUp1xThatIsKilledTakesNothingElseDown(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\ncommands:\n  slow: { script: 'echo $PPID >pid; exec sleep 600', timeout: 20m }\n"+
		"services:\n  web: { backend: process, command: [/bin/sleep, \"3600\"] }\n")
	w.must("apply")
	if !eventually(func() bool { return w.readyReason("service/web") == "True Running" }) {
		t.Fatalf("status = %v, want Ready", w.object("service/web")["status"])
	}
	kernel := w.kernelPID()
	ended := make(chan result, 1)
	go func() { ended <- w.up1x(nil, "run", "slow") }()
	pid := 0
	if !eventually(func() bool {
		data, _ := os.ReadFile(filepath.Join(w.ws, "pid"))
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return pid != 0
	}) {
		t.Fatal("the command does not run")
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if r := <-ended; r.code != 4 || !strings.Contains(r.stderr, "its outcome is not known") {
		t.Errorf("run = %d %q %q, want the outcome not known", r.code, r.stdout, r.stderr)
	}
	if got := phaseOf(w.runsOf("slow", "run")[0]); got != "Unknown" && got != "AwaitingInput" {
		t.Errorf("the Run is %s, want Unknown", got)
	}
	if got := w.kernelPID(); got != kernel {
		t.Errorf("the kernel is process %d, want %d still", got, kernel)
	}
	if got := w.readyReason("service/web"); got != "True Running" {
		t.Errorf("the Service of another plugin is %q, want it running", got)
	}
}

func TestTheHiddenCommandOfAPluginNeedsItsName(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, args := range [][]string{{plugins.Command}, {plugins.Command, "nothing"}} {
		if r := w.up1x(nil, args...); r.code != 2 || !strings.Contains(r.stderr, "events, exec, flow, http, runtime") {
			t.Errorf("up1x %v = %d %q, want 2 and the names of the plugins", args, r.code, r.stderr)
		}
	}
}

func TestThisMachineIsThereForAProjectThatRunsNoCommand(t *testing.T) {
	s, _ := itemServer(t)
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: api }\nhttpapis:\n  items: { baseURL: \""+s.URL+"/${refs['host/local'].status.outputs.os}\" }\n")
	w.must("apply")
	if r := w.atTerminal("", "run", "host/local", "--", "echo", "a"); r.code != 0 || !strings.Contains(r.stdout, "a\n") {
		t.Errorf("run host/local = %d %q %q, want the output of the program", r.code, r.stdout, r.stderr)
	}
	outputs, _ := w.object("host/local")["status"].(map[string]any)["outputs"].(map[string]any)
	if out := w.must("get", "httpapi/items", "--rendered").stdout; !strings.Contains(out, s.URL+"/"+fmt.Sprint(outputs["os"])) {
		t.Errorf("get --rendered = %s, want the os of host/local in it", out)
	}
	if n := len(w.runsOf("local", "probe")); n != 1 {
		t.Errorf("probes = %d, want one", n)
	}
}

func TestAnApprovalOfBeforeAnotherUp1xIsStale(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", strings.Replace(w.entry(), "commands:", "policies: [{ name: ask, kind: Command, action: run, approve: owner }]\ncommands:", 1))
	w.must("apply")
	run := awaited(t, w.up1x(nil, "run", "hello"))
	w.program = built.next
	w.must("apply")
	if r := w.up1x(nil, "approve", run); r.code == 0 {
		t.Errorf("approve = 0 %q, want it refused", r.stdout)
	}
	if got := phaseOf(w.object("run/" + run)); got != "Stale" {
		t.Errorf("the Run is %s, want Stale", got)
	}
}

// A Composition of a local Package, whose digest another up1x leaves as it is, runs a
// Command through another Composition in it.
func TestAnApprovalOfACompositionOfBeforeAnotherUp1xIsStale(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	kind := func(name, child string) string {
		return "---\napiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + name + "s.app.example.com }\nspec:\n" +
			"  group: app.example.com\n  names: { kind: " + strings.ToUpper(name[:1]) + name[1:] + ", plural: " + name + "s }\n  shorthand: " + name + "s\n" +
			"  owner: { compose: true }\n  versions: [{ name: v1, schema: { spec: { type: object } } }]\n" +
			"  compose: [{ id: in, template: " + child + " }]\n"
	}
	w.write("pkgs/app/up1x-package.yaml", "package: { name: app, version: 1.0.0 }\n"+
		kind("inner", "{ apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, hi] } }")+"  actions: [{ name: go, steps: [{ name: it, target: compose/in, action: run }] }]\n"+
		kind("outer", "{ apiVersion: app.example.com/v1, kind: Inner, spec: {} }")+"  actions: [{ name: go, steps: [{ name: it, target: compose/in, action: go }] }]\n")
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/app]\npolicies: [{ name: ask, kind: Outer, action: go, approve: owner }]\nouters: { shop: {} }\n")
	w.must("apply")
	run := awaited(t, w.up1x(nil, "run", "outer/shop", "go"))
	w.stopKernel()
	w.program = built.next
	if r := w.up1x(nil, "approve", run); r.code == 0 {
		t.Errorf("approve = 0 %q, want it refused", r.stdout)
	}
	if got := phaseOf(w.object("run/" + run)); got != "Stale" {
		t.Errorf("the Run is %s, want Stale", got)
	}
}

func TestKindsOfUp1xArePatchedAndDeletedAsThoseOfAPackage(t *testing.T) {
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\nservices:\n  web: { backend: process, command: [/bin/sleep, \"3600\"] }\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: longer }\nspec:\n  target: { kind: Service, name: web }\n  patch: { spec: { command: [/bin/sleep, \"7200\"] } }\n")
	w.must("apply")
	if out := w.must("get", "service/web", "--rendered").stdout; !strings.Contains(out, "7200") {
		t.Errorf("get --rendered = %s, want the patch of the Overlay", out)
	}
	if r := w.atTerminal("y\n", "delete", "--all"); r.code != 0 || !strings.Contains(r.stdout, "Service") {
		t.Errorf("delete --all = %d %q %q, want the Service in it", r.code, r.stdout, r.stderr)
	}
}

// kernelPID returns the PID of the kernel of the workspace.
func (w *world) kernelPID() int {
	w.t.Helper()
	loc, err := w.location()
	if err != nil {
		w.t.Fatal(err)
	}
	in, ok, err := daemon.ReadInfo(loc.Dir)
	if err != nil || !ok {
		w.t.Fatalf("no kernel runs: %v", err)
	}
	return in.PID
}

// watched is a local Package whose plugin leaves the file ran, and that needs the tool
// watched-tool.
func watched(ran string) map[string]string {
	return map[string]string{
		"pkgs/watched/up1x-package.yaml": "package: { name: watched, version: 1.0.0 }\nplugin: { type: exec, entry: bin/run, protocol: \"1\", roles: { kinds: [Thing], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n" +
			"tools: [{ name: watched-tool, version: \">=1\" }]\n",
		"pkgs/watched/bin/run": "#!/bin/sh\ntouch '" + ran + "'\n",
		"pkgs/watched/defs/thing.yaml": "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: things.watched.example.com }\nspec:\n" +
			"  group: watched.example.com\n  names: { kind: Thing, plural: things }\n  shorthand: things\n  owner: { plugin: watched }\n" +
			"  versions: [{ name: v1, schema: { spec: { type: object } } }]\n  lifecycle: { converge: make }\n" +
			"  actions: [{ name: make, traits: { effect: write, reversibility: reversible, privilege: user, runsPrograms: false } }]\n",
	}
}

// runOnce runs program, which writes the file left, and removes that. macOS looks at a new
// program before it first runs, which may take longer than the kernel waits for one that
// only tells it something.
func runOnce(t *testing.T, program, left string) {
	t.Helper()
	if !eventually(func() bool { return exec.CommandContext(t.Context(), program).Run() == nil }) {
		t.Fatalf("%s does not run", program)
	}
	if err := os.Remove(left); err != nil {
		t.Fatal(err)
	}
}

func TestLookingAtAWorkspaceRunsNoProgramOfItsPackages(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ran, asked, bin := filepath.Join(t.TempDir(), "ran"), filepath.Join(t.TempDir(), "asked"), t.TempDir()
	tool := filepath.Join(bin, "watched-tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\ntouch '"+asked+"'\necho 1.0.0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	runOnce(t, tool, asked)
	// Without a login shell, the kernel takes the PATH from here.
	w.env = append(w.env, "SHELL=", "PATH="+bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	for name, content := range watched(ran) {
		w.write(name, content)
	}
	if err := os.Chmod(filepath.Join(w.ws, "pkgs/watched/bin/run"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/watched]\nthings: { one: {} }\n")
	for _, args := range [][]string{{"check"}, {"expand"}, {"apply", "--dry-run"}} {
		if r := w.must(args...); args[0] != "check" && !strings.Contains(r.stdout, "one") {
			t.Errorf("up1x %v = %q, want the Thing", args, r.stdout)
		}
	}
	for _, file := range []string{ran, asked} {
		if _, err := os.Stat(file); err == nil {
			t.Fatalf("a program of a local Package left %s before the first apply", file)
		}
	}
	// The apply runs both, and fails as the first is no plugin.
	w.up1x(nil, "apply")
	for _, file := range []string{ran, asked} {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("the apply ran no program: %v", err)
		}
	}
}

func TestAnApprovalOfBeforeAChangedLocalPackageIsStale(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const def = "pkgs/app/up1x-package.yaml"
	app := func(word string) string {
		return `package: { name: app, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: apps.app.example.com }
spec:
  group: app.example.com
  names: { kind: App, plural: apps }
  shorthand: apps
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  compose:
    - id: cmd
      template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, ` + word + `] } }
  actions: [{ name: go, steps: [{ name: it, target: compose/cmd, action: run }] }]
`
	}
	w.write(def, app("one"))
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/app]\npolicies: [{ name: ask, kind: App, action: go, approve: owner }]\napps: { shop: {} }\n")
	w.must("apply")
	run := awaited(t, w.up1x(nil, "run", "app/shop", "go"))
	w.write(def, app("two"))
	if r := w.must("apply"); strings.Contains(r.stdout, "[y/N]") || !strings.Contains(r.stdout, "update App/shop") {
		t.Errorf("apply of a changed local Package = %q, want the change without a question", r.stdout)
	}
	if r := w.up1x(nil, "approve", run); r.code == 0 {
		t.Errorf("approve = 0 %q, want it refused", r.stdout)
	}
	if got := phaseOf(w.object("run/" + run)); got != "Stale" {
		t.Errorf("the Run is %s, want Stale", got)
	}
}
