package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/yamlval"
)

// backupRoot is a workspace of the kind Backup, which has no plugin and declares no Command:
// it packs a folder, measures what it packed, and says so when that is not empty.
const backupRoot = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/backup]\n" +
	"policies: [{ name: free, kind: [Backup, Host], action: [make, spoil, exec], allow: true }]\n" +
	"backups: { site: { folder: site } }\n"

const backupPackage = `package: { name: backup, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: backups.backup.example.com }
spec:
  group: backup.example.com
  names: { kind: Backup, plural: backups }
  shorthand: backups
  owner: { compose: true }
  versions:
    - { name: v1, schema: { spec: { type: object, required: [folder], properties: { folder: { type: string } } } } }
  actions:
    - name: make
      steps:
        - { target: host/local, action: exec, with: { args: [tar, -cf, "${self.metadata.name}.tar", "${self.spec.folder}"] } }
        - { name: size, target: host/local, action: exec, with: { args: [sh, -c, "wc -c < ${self.metadata.name}.tar"], output: integer }, timeout: 10m }
        - { name: say, target: host/local, action: exec, when: steps.size.outputs.value > 0, with: { args: [echo, "${steps.size.outputs.value} bytes"] } }
        - { name: empty, target: host/local, action: exec, when: steps.size.outputs.value == 0, with: { args: [echo, empty] } }
      outputs: { size: "${steps.size.outputs.value}" }
    - name: spoil
      steps:
        - { name: count, target: host/local, action: exec, with: { args: [echo, many], output: integer } }
        - { name: after, target: host/local, action: exec, with: { args: [echo, never] } }
`

func newBackups(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.write("up1x.yaml", backupRoot)
	w.write("pkgs/backup/up1x-package.yaml", backupPackage)
	w.write("site/index.html", "hello\n")
	w.must("apply")
	return w
}

func TestAKindOfStepsNeedsNoPluginAndNoCommand(t *testing.T) {
	t.Parallel()
	w := newBackups(t)
	r := w.must("run", "backup/site", "make")
	const want = "step-1: Host/local exec Succeeded in T\nsize: Host/local exec Succeeded in T\nsay: Host/local exec Succeeded in T\nBackup/site make Succeeded in T\n"
	if got := steady(r.stderr); got != want {
		t.Errorf("run said %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(w.ws, "site.tar")); err != nil || !strings.HasPrefix(r.stdout, "size: ") {
		t.Errorf("outputs = %q and the archive: %v; want its size", r.stdout, err)
	}
	size := strings.TrimSpace(strings.TrimPrefix(r.stdout, "size: "))
	// The log of the Run has those of its steps, each after its name.
	logs := w.must("logs", runName(t, r.stderr))
	if got := agoRun.ReplaceAllString(logs.stderr, "AGO"); !strings.HasSuffix(logs.stdout, size+" bytes\n") ||
		got != "step-1: Host/local exec Succeeded AGO\nsize: Host/local exec Succeeded AGO\nsay: Host/local exec Succeeded AGO\n" {
		t.Errorf("logs = %q %q, want those of each step with its name", logs.stdout, logs.stderr)
	}
	table := strings.Split(strings.TrimSpace(w.must("get", "run/"+runName(t, r.stderr), "--runs").stdout), "\n")
	var names []string
	for _, row := range table {
		names = append(names, strings.Fields(row)[1])
	}
	if !slices.Equal(names, []string{"STEP", "step-1", "size", "say"}) {
		t.Errorf("get --runs = %q, want a column with the name of each step", table)
	}
	// An agent gets the names too.
	var steps []string
	for _, s := range w.agent().call("up1x_get", `{"up1x_target":"run/`+runName(t, r.stderr)+`"}`).Steps {
		steps = append(steps, s.Step)
	}
	if !slices.Equal(steps, []string{"step-1", "size", "say"}) {
		t.Errorf("the steps that an agent gets = %q", steps)
	}
}

func TestAKindRunsStepsSideBySideAgainAndPastOneThatMayFail(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/meet]\nmeetings: { all: {} }\n")
	meets := func(name, mine, other string) string {
		return "            - { name: " + name + ", target: host/local, action: exec, with: { args: [sh, -c, 'touch " + mine + "; while [ ! -e " + other + " ]; do sleep 0.1; done'] }, timeout: 1m }\n"
	}
	w.write("pkgs/meet/up1x-package.yaml", "package: { name: meet, version: 1.0.0 }\n---\nkind: Definition\nmetadata: { name: meetings.meet.example.com }\nspec:\n"+
		"  names: { kind: Meeting, plural: meetings }\n  shorthand: meetings\n  actions:\n    - name: hold\n      traits: { reversibility: reversible, idempotent: true }\n      steps:\n"+
		"        - { name: bad, continueOnError: true, target: host/local, action: exec, with: { args: [\"false\"] } }\n"+
		"        - parallel:\n"+meets("a", "a", "b")+meets("b", "b", "a")+
		"        - { name: try, retry: { max: 2, backoff: 1s }, target: host/local, action: exec, with: { args: [sh, -c, 'echo >>tries; test $(wc -l <tries) -ge 2'] } }\n"+
		"      outputs: { bad: \"${steps.bad.phase}\" }\n")
	w.must("apply")
	r := w.must("run", "meeting/all", "hold")
	if r.stdout != "bad: Failed\n" {
		t.Errorf("outputs = %q, want that bad failed", r.stdout)
	}
	if got := steady(r.stderr); strings.Count(got, "\ntry: Host/local exec") != 2 || !strings.HasSuffix(got, "try: Host/local exec Succeeded in T\nMeeting/all hold Succeeded in T\n") {
		t.Errorf("run said %q, want each try of the last step", got)
	}
}

// TestExpandPrintsTheShortFormOfADefinitionInFull uses the two Definitions that the
// specification says are the same.
func TestExpandPrintsTheShortFormOfADefinitionInFull(t *testing.T) {
	t.Parallel()
	var forms []string
	for _, b := range blocks(t, "spec/package.md", "yaml") {
		if strings.Contains(b, "kind: Definition\n") {
			forms = append(forms, b)
		}
	}
	if len(forms) != 2 {
		t.Fatalf("the specification has the Definitions %q, want one in the short form and in full", forms)
	}
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/backup]\n---\napiVersion: backup.example.com/v1\nkind: Backup\nmetadata: { name: site }\nspec: { folder: "+w.ws+"/site }\n")
	w.write("site/index.html", "hello\n")
	const head = "package: { name: backup, version: 1.0.0 }\n---\n"
	w.write("pkgs/backup/up1x-package.yaml", head+forms[0])
	w.must("apply")
	if r := w.must("run", "backup/site"); !strings.Contains(r.stderr, "Backup/site make Succeeded") {
		t.Errorf("run = %q, want its only action", r.stderr)
	}

	out := w.must("expand").stdout
	got, err := yamlval.Parse("out", []byte(out))
	if err != nil {
		t.Fatal(err)
	}
	want, err := yamlval.Parse("spec", []byte(forms[1]))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("expand printed\n%s\nwant the Project, the Backup and the Definition", out)
	}
	if diff := cmp.Diff(want[0].Value, got[2].Value); diff != "" {
		t.Errorf("Definition (-specification +expand):\n%s", diff)
	}
	// What it printed takes the place of the short form.
	w.write("pkgs/backup/up1x-package.yaml", head+out[strings.LastIndex(out, "---\n")+4:])
	w.must("apply")
	if again := w.must("expand").stdout; again != out {
		t.Errorf("expand of what it printed gives\n%s\nwant\n%s", again, out)
	}
}

func TestAStepWhoseProgramWritesNoSuchTypeSaysThatItRan(t *testing.T) {
	t.Parallel()
	w := newBackups(t)
	r := w.up1x(nil, "run", "backup/site", "spoil")
	if r.code != 1 || !strings.Contains(r.stderr, "CallFailed: step count failed: ") || strings.Contains(r.stderr, "after:") {
		t.Errorf("run = %d %q, want it to fail at count", r.code, r.stderr)
	}
	if !strings.Contains(r.stderr, "InvalidOutput: ") || !strings.Contains(r.stderr, "many") {
		t.Errorf("run said %q, want that the program ran, and what it wrote", r.stderr)
	}
}

const deployRoot = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/deploy]\ndeploys: { site: {} }\n"

const deployPackage = `package: { name: deploy, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: deploys.deploy.example.com }
spec:
  group: deploy.example.com
  names: { kind: Deploy, plural: deploys, singular: deploy }
  shorthand: deploys
  owner: { compose: true }
  versions: [{ name: v1, schema: { spec: { type: object } } }]
  actions:
    - name: ship
      inputs: { type: object, properties: { to: { type: string, default: test } } }
      steps:
        - { name: count, target: host/local, action: exec, with: { args: [echo, "3"], output: integer } }
        - { name: tell, target: host/local, action: exec, when: steps.count.outputs.value > 1, with: { args: [echo, "${steps.count.outputs.value} to ${inputs.to}"] } }
      finally:
        - { target: host/local, action: exec, with: { args: [echo, done] } }
`

func TestOneAllowLetsAnAgentRunOneActionOfAKind(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/deploy/up1x-package.yaml", deployPackage)
	w.write("up1x.yaml", deployRoot)
	w.must("apply")
	agent := []string{"UP1X_AGENT=1"}
	run := awaited(t, w.up1x(agent, "run", "deploy/site", "ship", "--with", "to=prod"))
	// The agent may tell the person of the same steps.
	var told []string
	for _, in := range w.agent().call("up1x_get", `{"up1x_target":"run/`+run+`","subresource":"input"}`).Items {
		for _, n := range in.Spec.Plan.Nodes {
			told = append(told, fmt.Sprintf("%s %q %t", n.Step, n.When, n.Finally))
		}
	}
	if want := []string{`count "" false`, `tell "steps.count.outputs.value > 1" false`, `finally-1 "" true`}; !slices.Equal(told, want) {
		t.Errorf("the agent is told of the steps %q, want %q", told, want)
	}
	p := w.onTerminal("approve", run)
	p.sees(question)
	shown := p.plain()
	for _, text := range []string{
		"  why: Host/local: nothing says that it can be undone\n",
		"  step count: exec of Host/local:\n    inputs:\n      args: [\"echo\",\"3\"]\n",
		"  step tell: exec of Host/local:\n    when: \"steps.count.outputs.value > 1\"\n    inputs:\n      args:\n        - \"echo\"\n        - known only once the Run is under way, from steps.count\n",
		"  finally finally-1: exec of Host/local:\n    inputs:\n      args: [\"echo\",\"done\"]\n",
	} {
		if strings.Count(shown, text) != 1 {
			t.Errorf("the approval does not show once\n%s\nbut\n%s", text, shown)
		}
	}
	if strings.Contains(shown, "spec: {}") {
		t.Errorf("the approval shows an empty spec:\n%s", shown)
	}
	p.types("n\n")
	p.ends()

	// The Policy names the kind alone, and the agent gets no shell by it.
	allow := "policies:\n  - { name: ship, kind: Deploy, action: ship, " + byAgents(t) + "allow: true }\n"
	w.write("up1x.yaml", deployRoot+allow)
	w.must("apply")
	if r := w.up1x(agent, "run", "deploy/site", "ship"); r.code != 0 || !strings.Contains(r.stderr, "finally-1: Host/local exec Succeeded") {
		t.Errorf("run = %d %q, want it to run without a question", r.code, r.stderr)
	}
	awaited(t, w.up1x(agent, "run", "host/local", "--", "echo", "hi"))
	// A require of what a step runs asks all the same, and names its Policy.
	w.write("up1x.yaml", deployRoot+allow+"  - { name: look, kind: Host, action: exec, approve: owner }\n")
	w.must("apply")
	run = awaited(t, w.up1x(agent, "run", "deploy/site", "ship"))
	p = w.onTerminal("approve", run)
	p.sees(question)
	p.wantTimes(1, "why:", "why: Host/local: the Policy look asks first")
	p.types("n\n")
	p.ends()
}

func TestAKindOfStepsWithoutSuspendCannotBeStopped(t *testing.T) {
	t.Parallel()
	w := newBackups(t)
	if r := w.up1x(nil, "stop", "backup/site"); r.code == 0 || !strings.Contains(r.stderr, "backup/site cannot be stopped or started: a Backup has no field suspend") {
		t.Errorf("stop = %d %q, want it refused as the kind has no suspend", r.code, r.stderr)
	}
}

// toolsRoot is a workspace where one tool, as Ansible does, sets up servers and tells which, and
// another, as OpenTofu does, makes something of them and keeps its state in its folder.
const toolsRoot = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/tools]\n" +
	"playbooks: { hosts: { hosts: [a, b] } }\n" +
	"stacks: { net: { servers: \"${refs['playbook/hosts'].status.outputs.servers}\" } }\n"

const toolsPackage = `package: { name: tools, version: 1.0.0 }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: playbooks.tools.example.com }
spec:
  group: tools.example.com
  names: { kind: Playbook, plural: playbooks, singular: playbook }
  shorthand: playbooks
  owner: { compose: true }
  lifecycle: { converge: play }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { hosts: { type: array, items: { type: string } } } } } }]
  actions:
    - name: play
      traits: { reversibility: reversible, idempotent: true }
      steps:
        - name: run
          target: host/local
          action: exec
          with:
            args: [sh, -c, "printf '[' && for h in $1; do printf '%s\"%s.local\"' \"$sep\" $h; sep=,; done && printf ']'", sh, "${self.spec.hosts.join(' ')}"]
            output: { type: array, items: { type: string } }
      outputs: { servers: "${steps.run.outputs.value}" }
---
apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: stacks.tools.example.com }
spec:
  group: tools.example.com
  names: { kind: Stack, plural: stacks, singular: stack }
  shorthand: stacks
  owner: { compose: true }
  lifecycle: { converge: apply, delete: destroy }
  versions: [{ name: v1, schema: { spec: { type: object, properties: { servers: { type: array, items: { type: string } } } } } }]
  actions:
    - name: apply
      traits: { reversibility: reversible, idempotent: true }
      steps:
        - { target: host/local, action: exec, with: { args: [sh, -c, "echo \"$1\" >> \"$0/state\"", "${self.dir}", "${self.spec.servers.join(' ')}"] } }
      outputs: { state: "${self.dir}/state" }
    - name: destroy
      traits: { reversibility: reversible, idempotent: true }
      steps:
        - { target: host/local, action: exec, with: { args: [sh, -c, "cp \"$0/state\" destroyed", "${self.dir}"] } }
`

func TestOneApplyRunsAToolWithWhatAnotherOneGave(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("pkgs/tools/up1x-package.yaml", toolsPackage)
	w.write("up1x.yaml", toolsRoot)
	w.must("apply")
	outputs := func(ref string) map[string]any {
		status, _ := w.object(ref)["status"].(map[string]any)
		out, _ := status["outputs"].(map[string]any)
		return out
	}
	// The second tool follows by itself.
	var state string
	holds := func(want string) {
		t.Helper()
		if !eventually(func() bool {
			state, _ = outputs("stack/net")["state"].(string)
			data, _ := os.ReadFile(state)
			return string(data) == want
		}) {
			t.Fatalf("the Stack keeps its state in %q, and that is not %q", state, want)
		}
	}
	holds("a.local b.local\n")
	w.write("up1x.yaml", strings.Replace(toolsRoot, "[a, b]", "[a, c]", 1))
	w.must("apply")
	holds("a.local b.local\na.local c.local\n")

	// Its delete runs with the state that is there.
	w.write("up1x.yaml", strings.Replace(toolsRoot, "stacks:", "# stacks:", 1))
	if r := w.up1x(nil, "delete", "stack/net"); r.code != 0 {
		t.Fatalf("delete = %d %q %q", r.code, r.stdout, r.stderr)
	}
	if data, err := os.ReadFile(filepath.Join(w.ws, "destroyed")); err != nil || string(data) != "a.local b.local\na.local c.local\n" {
		t.Errorf("destroy got the state %q, %v", data, err)
	}
	if r := w.up1x(nil, "get", "stack/net"); r.code == 0 {
		t.Errorf("the Stack is still there: %s", r.stdout)
	}
	// The state outlives the Stack, and the workspace does not go without a word about it.
	if r := w.up1x(nil, "workspace", "remove"); r.code != 2 || !strings.Contains(r.stderr, filepath.Dir(state)+" (") {
		t.Errorf("workspace remove = %d %q %q, want it refused with the folder", r.code, r.stdout, r.stderr)
	}
	p := w.onTerminal("workspace", "remove", "--force")
	p.sees("[y/N]")
	p.types("y\n")
	p.ends()
	if _, err := os.Stat(state); err == nil {
		t.Errorf("%s is still there", state)
	}
}
