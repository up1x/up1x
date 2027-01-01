package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// failingRoot is a workspace whose Workflows, and a Composition, run a Command that fails.
const failingRoot = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/app]\n" +
	"policies: [{ name: free, kind: Command, action: run, allow: true }]\n" +
	"commands:\n" +
	"  test: { argv: [echo, tested] }\n" +
	"  broken: { script: 'echo \"kaput $TOKEN\" >&2; exit 3', secrets: { TOKEN: { secret: token, key: value } } }\n" +
	"  worse: { script: 'echo worse >&2; exit 4' }\n" +
	"  leaks: { argv: [./hunter2, -c, 'echo \"kaput $TOKEN\" >&2; exit 6'], secrets: { TOKEN: { secret: token, key: value } } }\n" +
	"  again: { script: '[ -e mended ] || exit 5' }\n" +
	"workflows:\n" +
	"  ci:\n    steps:\n" +
	"      - { name: test, target: command/test, action: run }\n" +
	"      - { name: broken, target: command/broken, action: run }\n" +
	"  outer:\n    steps:\n" +
	"      - { name: ci, target: workflow/ci, action: run }\n" +
	"  both:\n    steps:\n      - parallel:\n" +
	"          - { name: broken, target: command/broken, action: run }\n" +
	"          - { name: worse, target: command/worse, action: run }\n" +
	"  tells:\n    steps:\n" +
	"      - { name: leaks, target: command/leaks, action: run }\n" +
	"  mends:\n    steps:\n" +
	"      - { name: test, target: command/test, action: run }\n" +
	"      - { name: again, target: command/again, action: run }\n" +
	"    outputs: { again: \"${steps.again.phase}\" }\n" +
	"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: token }\nspec: {}\n"

// appDefinition is a Composition of a Command that fails, which its action go runs, and of a
// Service that does not start.
const appDefinition = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: apps.app.example.com }
spec:
  group: app.example.com
  names: { kind: App, plural: apps, singular: app }
  shorthand: apps
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]
  actions:
    - { name: go, steps: [{ name: tell, target: compose/cmd, action: run }] }
  compose:
    - id: cmd
      template:
        apiVersion: exec.up1x.dev/v1alpha1
        kind: Command
        spec: { script: "echo kaput >&2; exit 7" }
    - id: web
      template:
        apiVersion: runtime.up1x.dev/v1alpha1
        kind: Service
        spec: { backend: process, command: [./hunter2], secrets: { TOKEN: { secret: token, key: value } } }
`

// siteDefinition is a Composition of a Command, which its actions show and wipe run.
const siteDefinition = `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.site.example.com }
spec:
  group: site.example.com
  names: { kind: Site, plural: sites, singular: site }
  shorthand: sites
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]
  actions:
    - { name: show, steps: [{ name: it, target: compose/cmd, action: run }] }
    - { name: wipe, traits: { reversibility: irreversible }, steps: [{ name: it, target: compose/cmd, action: run }] }
  compose:
    - { id: cmd, template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [echo, done] } } }
`

// withFailing is a world of failingRoot, applied.
func withFailing(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.write("up1x.yaml", failingRoot)
	w.write("pkgs/app/up1x-package.yaml", "package: { name: app, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
	w.write("pkgs/app/defs/app.yaml", appDefinition)
	w.must("apply")
	if r := w.up1xWithStdin(nil, "hunter2", "secret", "set", "token"); r.code != 0 {
		t.Fatalf("secret set = %d %q", r.code, r.stderr)
	}
	return w
}

// shortRun matches what a command says of the end of a Run that differs each time.
var shortRun = regexp.MustCompile(`in [0-9.]+m?s \(run/…[0-9a-f]+\)`)

// steady returns what a command said without what differs each time.
func steady(text string) string { return shortRun.ReplaceAllString(text, "in T") }

func TestRunTellsHowEachStepEnded(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	r := w.up1x(nil, "run", "ci")
	const want = "test: Command/test run Succeeded in T\n" +
		"kaput ***\nbroken: Command/broken run Failed in T\nup1x: ExitCode: sh exited with exit code 3\n" +
		"Workflow/ci run Failed in T\nup1x: CallFailed: step broken failed: sh exited with exit code 3; the steps that succeeded: [test]\n"
	if got := steady(r.stderr); r.code != 1 || r.stdout != "" || got != want {
		t.Errorf("run = %d %q %q, want 1 and\n%q", r.code, r.stdout, got, want)
	}
	// The error that is stored says it too.
	if e := w.must("get", "run/"+runName(t, r.stderr), "-o", "yaml").stdout; !strings.Contains(e, "step broken failed: sh exited with exit code 3") || strings.Contains(e, "hunter2") {
		t.Errorf("the Run = %s, want why its step failed", e)
	}
}

func TestATerminalNamesTheLogOfTheStepThatFailed(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	for _, name := range []string{"ci", "outer"} {
		p := w.onTerminal("run", name)
		code := p.ends()
		_, line, _ := strings.Cut(p.screen(), "Command/broken run \x1b[31mFailed")
		line, _, _ = strings.Cut(line, "\n")
		_, step, _ := strings.Cut(line, "(run/…")
		step, _, _ = strings.Cut(step, ")")
		if code != 1 || step == "" || strings.Count(p.screen(), "next: ") != 1 || !strings.HasSuffix(strings.TrimSpace(p.screen()), "next: up1x logs "+step) {
			t.Errorf("run %s = %d, want it to end with the log of the step, %s:\n%s", name, code, step, p.screen())
		}
		if !strings.Contains(p.screen(), "kaput ***") || !strings.Contains(p.screen(), "sh exited with exit code 3") {
			t.Errorf("run %s does not say why the step failed:\n%s", name, p.screen())
		}
	}
}

func TestATerminalShowsTheStepThatRuns(t *testing.T) {
	t.Parallel()
	w, gate := withSteps(t)
	p := w.onTerminal("run", "held")
	p.sees("Workflow/held run Running ")
	p.sees("  slow: Command/slow run Running ")
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := p.ends(); code != 0 || !strings.Contains(p.screen(), "Command/slow run \x1b[32mSucceeded") {
		t.Errorf("run = %d, want the end of the step:\n%s", code, p.screen())
	}
}

func TestTheEndOfAWorkflowOfAWorkflowNamesTheDeepestStepThatFailed(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	r := w.up1x(nil, "run", "outer")
	const want = "test: Command/test run Succeeded in T\n" +
		"kaput ***\nbroken: Command/broken run Failed in T\nup1x: ExitCode: sh exited with exit code 3\n" +
		"ci: Workflow/ci run Failed in T\nup1x: CallFailed: step broken failed: sh exited with exit code 3; the steps that succeeded: [test]\n" +
		"Workflow/outer run Failed in T\nup1x: CallFailed: step ci failed: step broken failed: sh exited with exit code 3; the steps that succeeded: [test]\n"
	if got := steady(r.stderr); r.code != 1 || r.stdout != "" || got != want {
		t.Errorf("run = %d %q %q, want 1 and\n%q", r.code, r.stdout, got, want)
	}
}

func TestEachOfTwoStepsThatFailSideBySideIsTold(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	r := w.up1x(nil, "run", "both")
	got := steady(r.stderr)
	for _, want := range []string{
		"kaput ***\nbroken: Command/broken run Failed in T\nup1x: ExitCode: sh exited with exit code 3\n",
		"worse\nworse: Command/worse run Failed in T\nup1x: ExitCode: sh exited with exit code 4\n",
		"up1x: CallFailed: step broken failed: sh exited with exit code 3; step worse failed: sh exited with exit code 4\n",
	} {
		if r.code != 1 || strings.Count(got, want) != 1 {
			t.Errorf("run = %d %q, want %q once", r.code, got, want)
		}
	}
}

func TestAPartOfACompositionThatFailsIsToldByRunAndByApply(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	w.write("up1x.yaml", strings.Replace(failingRoot, "commands:\n", "apps: { shop: {} }\ncommands:\n", 1))
	r := w.up1x(nil, "apply")
	stdout := steady(r.stdout)
	const step = "up1x: StartFailed: start ./***: "
	if r.code != 1 || !strings.Contains(stdout, "Service/shop-web apply Failed in T\nApp/shop converge Failed in T\n") ||
		!strings.HasPrefix(r.stderr, step) || !strings.Contains(r.stderr, "\nup1x: CallFailed: call web failed: start ./***: ") {
		t.Errorf("apply = %d %q %q, want why the Service failed", r.code, stdout, r.stderr)
	}
	r = w.up1x(nil, "run", "app/shop", "go")
	const want = "kaput\ntell: Command/shop-cmd run Failed in T\nup1x: ExitCode: sh exited with exit code 7\n" +
		"App/shop go Failed in T\nup1x: CallFailed: step tell failed: sh exited with exit code 7\n"
	if got := steady(r.stderr); r.code != 1 || r.stdout != "" || got != want {
		t.Errorf("run = %d %q %q, want why the Command failed", r.code, r.stdout, got)
	}
}

func TestASecretInTheErrorOfAStepIsShownNowhere(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	// A program that exists, since one that does not fails in another way on each system.
	if err := os.Symlink("/bin/sh", filepath.Join(w.ws, "hunter2")); err != nil {
		t.Fatal(err)
	}
	r := w.up1x(nil, "run", "tells")
	const want = "kaput ***\nleaks: Command/leaks run Failed in T\nup1x: ExitCode: ./*** exited with exit code 6\n" +
		"Workflow/tells run Failed in T\nup1x: CallFailed: step leaks failed: ./*** exited with exit code 6\n"
	if got := steady(r.stderr); r.code != 1 || r.stdout != "" || got != want {
		t.Errorf("run = %d %q %q, want 1 and\n%q", r.code, r.stdout, got, want)
	}
	runs, logs := w.must("get", "runs", "-o", "json").stdout, w.must("logs", "tells")
	if !strings.Contains(runs, "step leaks failed: ./*** exited with exit code 6") || !strings.Contains(logs.stdout+logs.stderr, "kaput ***") {
		t.Errorf("the Runs = %s and the logs = %q %q, want why the step failed", runs, logs.stdout, logs.stderr)
	}
	if all := r.stdout + r.stderr + runs + logs.stdout + logs.stderr; strings.Contains(all, "hunter2") {
		t.Errorf("the value of the Secret is shown: %s", all)
	}
}

func TestARetryTellsOnlyOfTheStepsThatItRuns(t *testing.T) {
	t.Parallel()
	w := withFailing(t)
	r := w.up1x(nil, "run", "mends")
	if got := steady(r.stderr); r.code != 1 || !strings.Contains(got, "Command/test run Succeeded in T\n") {
		t.Fatalf("run = %d %q, want it to fail after the first step", r.code, r.stderr)
	}
	w.write("mended", "")
	r = w.must("run", "retry", runName(t, r.stderr))
	if got := steady(r.stderr); got != "again: Command/again run Succeeded in T\nWorkflow/mends run Succeeded in T\n" || r.stdout != "again: Succeeded\n" {
		t.Errorf("retry = %q %q, want the step that ran alone, and the outputs of the Workflow", r.stdout, got)
	}
}

func TestApproveOfARunTellsHowEachStepEnded(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("up1x.yaml", "up1x: 1\nproject: { name: shop }\n"+
		"policies: [{ name: free, kind: Command, action: run, allow: true }]\ncommands:\n  test: { argv: [echo, tested] }\n"+
		"workflows:\n  asks:\n    steps:\n"+
		"      - { name: test, target: command/test, action: run }\n"+
		"      - { name: who, ask: { type: text, prompt: Who? } }\n"+
		"      - { name: more, target: command/test, action: run }\n")
	w.must("apply")
	p := w.onTerminal("run", "asks")
	p.sees("Who?")
	if !strings.Contains(p.screen(), "Command/test run \x1b[32mSucceeded") {
		t.Errorf("the question comes before the end of the first step:\n%s", p.screen())
	}
	p.types(ctrlC)
	p.ends()
	p = w.onTerminal("approve", runNameOf(w.lastRunOf("asks")))
	p.sees("Who?")
	p.types("me\n")
	if code := p.ends(); code != 0 || strings.Count(p.screen(), "Command/test run \x1b[32mSucceeded") != 2 {
		t.Errorf("approve = %d, want the end of both steps:\n%s", code, p.screen())
	}
}

func TestOnlyAStepThatIsSaidToBeIrreversibleIsWarnedOf(t *testing.T) {
	t.Parallel()
	const root = "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/site]\nsites: { shop: {} }\n" +
		"commands:\n  test: { argv: [echo, tested] }\n  drop: { argv: [echo, dropped] }\n" +
		"workflows:\n" +
		"  plain:\n    steps: [{ name: a, target: command/test, action: run }, { name: b, target: site/shop, action: show }]\n" +
		"  wipes:\n    steps: [{ name: c, target: site/shop, action: wipe }]\n" +
		"  outer:\n    steps: [{ name: d, target: workflow/plain, action: run }, { name: e, target: workflow/wipes, action: run }]\n" +
		"policies:\n  - { name: commands, kind: Command, action: run, allow: true }\n  - { name: shows, kind: Site, action: show, allow: true }\n  - { name: wipes, kind: Site, action: wipe, allow: true }\n"
	for name, tc := range map[string]struct {
		traits   string
		workflow string
		plan     []string // What its dry run warns of.
		log      []string // What its log, and those of its steps, warn of.
	}{
		"nobody says so":           {"", "plain", nil, nil},
		"an action says so":        {"", "wipes", []string{"wipe of site/shop"}, []string{"step c runs wipe of Site shop"}},
		"a step further down does": {"", "outer", []string{"run of workflow/wipes"}, []string{"step e runs run of Workflow wipes", "step c runs wipe of Site shop"}},
		"the files of the workspace": {
			"traits: [{ kind: Command, action: run, set: { reversibility: irreversible } }]\n", "plain",
			[]string{"run of command/test", "show of site/shop"},
			[]string{"step a runs run of Command test", "step b runs show of Site shop"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.write("up1x.yaml", root+tc.traits)
			w.write("pkgs/site/up1x-package.yaml", "package: { name: site, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n")
			w.write("pkgs/site/defs/site.yaml", siteDefinition)
			w.must("apply")
			var plan, log []string
			for _, m := range regexp.MustCompile(`warning: (.*) cannot be undone\n`).FindAllStringSubmatch(w.must("run", tc.workflow, "--dry-run").stderr, -1) {
				plan = append(plan, m[1])
			}
			if r := w.must("run", tc.workflow); strings.Count(r.stderr, ", which cannot be undone\n") != len(tc.plan) {
				t.Errorf("run = %q, want it to warn of each of its own steps that %q names", r.stderr, tc.plan)
			}
			for _, m := range regexp.MustCompile(`up1x: (.*), which cannot be undone\n`).FindAllStringSubmatch(w.must("logs", tc.workflow).stderr, -1) {
				log = append(log, m[1])
			}
			slices.Sort(plan)
			slices.Sort(log)
			slices.Sort(tc.log)
			if !slices.Equal(plan, tc.plan) || !slices.Equal(log, tc.log) {
				t.Errorf("warnings of the plan = %q and of the logs = %q, want %q and %q", plan, log, tc.plan, tc.log)
			}
		})
	}
}
