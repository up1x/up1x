package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/jsonrpc"
)

// callerRoot is an entry file with the Command format, which prints the folder that it
// runs in, that of its caller, the Command here, which runs in the workspace, and what runs
// format in turn.
const callerRoot = `up1x: 1
project: { name: tools }
commands:
  format: { argv: [pwd, -P], runIn: caller }
  here: { argv: [pwd, -P] }
  asks: { script: "pwd -P; test -e done", runIn: caller, workdir: sub }
workflows:
  tidy: { steps: [{ name: format, target: command/format, action: run }] }
  plain: { steps: [{ name: here, target: command/here, action: run }] }
`

// folder makes the folder name beside the workspace of w, and returns its path.
func (w *world) folder(name string) string {
	w.t.Helper()
	dir := filepath.Join(filepath.Dir(w.ws), name)
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		w.t.Fatal(err)
	}
	return dir
}

// callerDir returns spec.callerDir of the Run r, or "".
func callerDir(r map[string]any) string {
	spec, _ := r["spec"].(map[string]any)
	dir, _ := spec["callerDir"].(string)
	return dir
}

func TestACommandOfTheUserWorkspaceRunsWhereItIsCalled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	global := *w
	global.ws = filepath.Join(filepath.Dir(w.cfg), "global")
	if err := os.MkdirAll(global.ws, 0o700); err != nil {
		t.Fatal(err)
	}
	global.write("up1x.yaml", callerRoot)
	t.Cleanup(global.stopKernel)
	w.must("-g", "apply")
	shop := w.folder("shop")
	for _, args := range [][]string{{"-g", "run", "format"}, {"-g", "-C", "sub", "run", "format"}} {
		want := shop
		if args[1] == "-C" {
			want = filepath.Join(shop, "sub")
		}
		if r := w.from(shop, args...); r.code != 0 || r.stdout != want+"\n" {
			t.Errorf("up1x %v = %d %q %q, want it to run in %s", args, r.code, r.stdout, r.stderr, want)
		}
	}
	if r := w.from(shop, "-g", "run", "here"); r.stdout != global.ws+"\n" {
		t.Errorf("a Command without runIn runs in %q, want the workspace", r.stdout)
	}
	if dir := callerDir(global.runsOf("here", "run")[0]); dir != "" {
		t.Errorf("the Run of a Command without runIn holds the folder %s", dir)
	}
	log := w.must("-g", "audit", "export").stdout
	if !strings.Contains(log, `"callerDir":"`+shop+`"`) {
		t.Errorf("the audit log does not name %s:\n%s", shop, log)
	}
}

func TestTheFolderOfTheCallerIsPartOfWhatIsApproved(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", callerRoot+"policies: [{ name: look, kind: Command, action: run, approve: owner }]\n")
	w.must("apply")
	shop, other := w.folder("shop"), w.folder("other")
	link := filepath.Join(filepath.Dir(shop), "link")
	if err := os.Symlink(shop, link); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(w.ws, "up1x.yaml")
	run := awaited(t, w.up1x(nil, "-C", link, "-f", entry, "run", "asks"))

	// The link leads elsewhere by the time of the answer, which comes from elsewhere too.
	if err := errors.Join(os.Remove(link), os.Symlink(other, link)); err != nil {
		t.Fatal(err)
	}
	p := w.onTerminal("approve", run)
	p.sees("runs from: \"" + shop + "\"")
	p.sees(question)
	p.types("y\n")
	p.ends()
	sub := filepath.Join(shop, "sub")
	if !eventually(func() bool { return w.up1x(nil, "logs", run).stdout == sub+"\n" }) {
		t.Errorf("the Run printed %q, want %s", w.up1x(nil, "logs", run).stdout, sub)
	}

	// It failed, as nothing is done there, and is retried from another folder.
	if !eventually(func() bool { return phaseOf(w.runsOf("asks", "run")[0]) == "Failed" }) {
		t.Fatalf("the Run is %s, want Failed", phaseOf(w.runsOf("asks", "run")[0]))
	}
	if err := os.WriteFile(filepath.Join(sub, "done"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	again := awaited(t, w.from(other, "-f", entry, "run", "retry", run))
	w.must("approve", again)
	if !eventually(func() bool { return w.up1x(nil, "logs", again).stdout == sub+"\n" }) {
		t.Errorf("the retry printed %q, want %s", w.up1x(nil, "logs", again).stdout, sub)
	}
}

func TestTheStepsOfAWorkflowRunWhereItIsCalled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/site/up1x-package.yaml", `package: { name: site, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.site.example.com }
spec:
  group: site.example.com
  names: { kind: Site, plural: sites, singular: site }
  shorthand: sites
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  compose:
    - { id: format, template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [pwd, -P], runIn: caller } } }
  actions:
    - { name: tidy, steps: [{ name: format, target: compose/format, action: run }] }
`)
	w.write("up1x.yaml", strings.Replace(callerRoot, "commands:", "packages: [./pkgs/site]\nsites: { blog: {} }\ncommands:", 1))
	w.must("apply")
	shop := w.folder("shop")
	entry := filepath.Join(w.ws, "up1x.yaml")
	// What a Workflow calls is known once a Run of it was judged, so the first one has the
	// folder in any case.
	for _, name := range []string{"tidy", "plain", "plain"} {
		if r := w.from(shop, "-f", entry, "run", "workflow/"+name); r.code != 0 {
			t.Fatalf("run %s = %d %q", name, r.code, r.stderr)
		}
	}
	if r := w.from(shop, "-f", entry, "run", "site/blog", "tidy"); r.code == 4 {
		w.must("approve", awaited(t, r), "--wait", "1m")
	}
	for name, want := range map[string]string{"format": shop, "tidy": shop, "plain": "", "here": "", "blog-format": shop, "blog": shop} {
		action := "run"
		if name == "blog" {
			action = "tidy"
		}
		rs := w.runsOf(name, action)
		if len(rs) == 0 || callerDir(rs[len(rs)-1]) != want {
			t.Errorf("Runs of %s = %v, want the last with the folder %q", name, rs, want)
		}
	}
	if rs := w.runsOf("blog-format", "run"); len(rs) == 1 {
		meta, _ := rs[0]["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		if !eventually(func() bool { return w.up1x(nil, "logs", name).stdout == shop+"\n" }) {
			t.Errorf("the call of the Composition printed %q, want %s", w.up1x(nil, "logs", name).stdout, shop)
		}
	}
}

func TestARetryOfACompositionReusesTheCallsOfTheSameFolder(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const command = "template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { runIn: caller, "
	w.write("pkgs/site/up1x-package.yaml", `package: { name: site, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.site.example.com }
spec:
  group: site.example.com
  names: { kind: Site, plural: sites, singular: site }
  shorthand: sites
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  compose:
    - { id: build, `+command+`argv: [touch, built] } } }
    - { id: push, `+command+`argv: [test, -e, done] } } }
  actions:
    - { name: ship, steps: [{ name: build, target: compose/build, action: run }, { name: push, target: compose/push, action: run }] }
`)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: tools }\npackages: [./pkgs/site]\nsites: { blog: {} }\n")
	w.must("apply")
	shop := w.folder("shop")
	run := func(dir string, args ...string) {
		t.Helper()
		if r := w.from(dir, append([]string{"-f", filepath.Join(w.ws, "up1x.yaml"), "run"}, args...)...); r.code == 4 {
			w.up1x(nil, "approve", awaited(t, r), "--wait", "1m")
		}
	}
	run(shop, "site/blog", "ship")
	first := w.runsOf("blog", "ship")
	if len(first) != 1 || phaseOf(first[0]) != "Failed" {
		t.Fatalf("the Runs of the Composition are %v, want one that failed", first)
	}
	if err := os.WriteFile(filepath.Join(shop, "done"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run(w.folder("other"), "retry", runNameOf(first[0]))
	if rs := w.runsOf("blog", "ship"); len(rs) != 2 || phaseOf(rs[1]) != "Succeeded" || callerDir(rs[1]) != shop {
		t.Errorf("the Runs of the Composition are %v, want the retry to succeed in %s", rs, shop)
	}
	if n := len(w.runsOf("blog-build", "run")); n != 1 {
		t.Errorf("build ran %d times, want once", n)
	}
}

func TestARunWithoutACallerFailsBeforeItsCommandStarts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", callerRoot+"sources: { second: { type: cron, schedule: \"* * * * * *\", timezone: UTC } }\n"+
		"triggers:\n  tick: { source: source/second, run: [{ target: command/format, action: run }], throttle: { per: \"'all'\", window: 1h } }\n")
	w.must("apply")
	var r map[string]any
	if !eventually(func() bool {
		rs := w.runsOf("format", "run")
		if len(rs) == 0 {
			return false
		}
		r = rs[0]
		return failure(r) != ""
	}) {
		t.Fatalf("the Run of the Trigger is %v, want it Failed", r)
	}
	if status, _ := r["status"].(map[string]any); failure(r) != "NoCallerDir" || status["startedAt"] != nil {
		t.Errorf("the Run of the Trigger = %v, want NoCallerDir before it starts", r["status"])
	}
}

func TestAServerRunsNothingInAFolderOfItsCallers(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", callerRoot+"---\napiVersion: exec.up1x.dev/v1alpha1\nkind: Host\nmetadata: { name: local }\nspec: {}\n"+
		"---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"user:siti\"] }\n")
	w.must("apply", "--save-only")
	address := w.serve()
	w.must("apply", "--save-only")
	siti := newPerson(t, "contexts: { team: { url: \"http://"+address+"\" } }\n", strings.TrimSpace(w.must("serve", "token", "create", "user:siti").stdout))
	for who, r := range map[string]result{"another machine": siti.up1x("run", "command/format"), "the machine of the server": w.up1x(nil, "run", "command/format")} {
		if r.code != 1 || !strings.Contains(r.stderr, "NoCallerDir") {
			t.Errorf("run from %s = %d %q, want NoCallerDir", who, r.code, r.stderr)
		}
	}
	err := w.caller("cli").Call(t.Context(), api.MethodRun, api.RunParams{Target: api.Ref{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Name: "format"}, CallerDir: "/tmp"}, nil)
	if je, ok := errors.AsType[*jsonrpc.Error](err); !ok || !strings.Contains(je.Message, "callerDir") {
		t.Errorf("api/run with a folder on a server = %v, want it refused", err)
	}
}

func TestAnAgentRunsInTheFolderThatItsServerWasStartedIn(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", callerRoot)
	w.must("apply")
	a := w.agent()
	res := a.call("up1x_run", `{"up1x_target":"command/format"}`)
	if dir := callerDir(w.object("run/" + res.Run)); dir != w.ws {
		t.Errorf("the Run of the agent has the folder %q, want %s", dir, w.ws)
	}
	for _, args := range []string{`{"up1x_target":"command/format","callerDir":"/tmp"}`, `{"up1x_target":"command/format","inputs":{"callerDir":"/tmp"}}`} {
		if out := a.request("tools/call", `,"name":"up1x_run","arguments":`+args); !out.Result.IsError {
			t.Errorf("up1x_run %s = %+v, want it refused", args, out.Result)
		}
	}
}

func TestTheFolderOfACallMustBeThereAndCountsForItsKey(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", callerRoot)
	w.must("apply")
	shop, other := w.folder("shop"), w.folder("other")
	c := w.caller("cli")
	call := func(name, dir, key string) error {
		return c.Call(t.Context(), api.MethodRun, api.RunParams{
			Target: api.Ref{APIVersion: "exec.up1x.dev/v1alpha1", Kind: "Command", Name: name}, CallerDir: dir, IdempotencyKey: key,
		}, nil)
	}
	for _, dir := range []string{"sub", filepath.Join(shop, "gone"), filepath.Join(w.ws, "up1x.yaml")} {
		if err := call("format", dir, ""); err == nil {
			t.Errorf("a Run from %s was made, want it refused", dir)
		}
		// One that needs no folder does not care.
		if err := call("here", dir, ""); err != nil {
			t.Errorf("a Run without runIn from %s = %v", dir, err)
		}
	}
	if err := call("format", shop, "k"); err != nil {
		t.Fatal(err)
	}
	if err := call("format", shop, "k"); err != nil {
		t.Errorf("the same call again = %v", err)
	}
	if err := call("format", other, "k"); err == nil || !strings.Contains(err.Error(), "another folder") {
		t.Errorf("the same key from another folder = %v, want a conflict", err)
	}
}
