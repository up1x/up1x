package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// linksPackage has the kind Link, whose converge runs a shell script and gives what that
// prints, and the kind Gate, which is a Link that nobody says can be undone, so that its
// converge asks for an approval.
var linksPackage = "package: { name: links, version: 1.0.0 }\n---\n" + linkKind("Link", "traits: { reversibility: reversible, idempotent: true }") +
	"---\n" + linkKind("Gate", "description: asks")

func linkKind(kind, claim string) string {
	name := strings.ToLower(kind)
	return `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: ` + name + `s.links.example.com }
spec:
  group: links.example.com
  names: { kind: ` + kind + `, plural: ` + name + `s, singular: ` + name + ` }
  shorthand: ` + name + `s
  owner: { compose: true }
  lifecycle: { converge: make }
  versions: [{ name: v1, schema: { spec: { type: object, required: [run], properties: { run: { type: string }, from: { type: string }, and: { type: string } } } } }]
  actions:
    - name: make
      ` + claim + `
      steps:
        - { name: run, target: host/local, action: exec, with: { args: [sh, -c, "${self.spec.run}"], output: string } }
      outputs: { out: "${steps.run.outputs.value}" }
`
}

// chainRoot is three Links, each of which reads what the one before it gave.
const chainRoot = `up1x: 1
project: { name: shop }
packages: [./pkgs/links]
links:
  a: { run: echo one }
  b: { run: echo two, from: '${refs["link/a"].status.outputs.out}' }
  c: { run: echo three, from: '${refs["link/b"].status.outputs.out}' }
`

// lastAsks is chainRoot with a Gate as the last one.
var lastAsks = strings.Replace(chainRoot, "  c:", "gates:\n  c:", 1)

func newChain(t *testing.T, root string) *world {
	t.Helper()
	w := newWorld(t)
	w.write("pkgs/links/up1x-package.yaml", linksPackage)
	w.write("up1x.yaml", root)
	return w
}

// madeLine matches the line that tells how the converge of a Link or a Gate ended.
var madeLine = regexp.MustCompile(`(?m)^  ([✓✗?]) ((?:link|gate)/\w+) make (?:.*\((Superseded)\))?`)

// made returns how each converge went that out tells of, in order.
func made(out string) string {
	var all []string
	for _, m := range madeLine.FindAllStringSubmatch(out, -1) {
		all = append(all, m[2]+" "+map[string]string{"✓": "Succeeded", "✗": "Failed", "?": "awaits"}[m[1]]+m[3])
	}
	return strings.Join(all, ", ")
}

func TestAnApplyWaitsForAllThatFollowsFromItsRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		root, want string
		code       int
		says       []string
	}{
		"all succeed": {root: chainRoot, want: "link/a Succeeded, link/b Succeeded, link/c Succeeded", says: []string{"\n✓ applied: 4 created\n"}},
		"the last one fails": {
			root: strings.Replace(chainRoot, "echo three", "echo broken >&2; exit 3", 1), code: 1,
			want: "link/a Succeeded, link/b Succeeded, link/c Failed", says: []string{"\n✗ applied: 4 created, 1 failed\n", "\n      ✗ run "},
		},
		"the last one never starts": {root: strings.Replace(chainRoot, "echo two", "exit 3", 1), code: 1, want: "link/a Succeeded, link/b Failed"},
		"the last one asks":         {root: lastAsks, code: 4, want: "link/a Succeeded, link/b Succeeded, gate/c awaits", says: []string{", 1 awaiting", "  ? gate/c make                    up1x approve "}},
		"one asks and another fails": {
			root: lastAsks + "  d: { run: echo four, from: '${refs[\"link/a\"].status.outputs.out}' }\n" +
				"---\napiVersion: links.example.com/v1\nkind: Link\nmetadata: { name: e }\nspec: { run: exit 5, from: '${refs[\"link/b\"].status.outputs.out}' }\n",
			code: 1, want: "link/a Succeeded, link/b Succeeded, gate/d awaits, gate/c awaits, link/e Failed", says: []string{"1 failed, 2 awaiting"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newChain(t, tc.root)
			r := w.up1x(nil, "apply")
			if r.code != tc.code || made(r.stdout) != tc.want {
				t.Errorf("apply = %d %q, want %d and %q\n%s%s", r.code, made(r.stdout), tc.code, tc.want, r.stdout, r.stderr)
			}
			for _, text := range tc.says {
				if !strings.Contains(r.stdout+r.stderr, text) {
					t.Errorf("apply does not say %q:\n%s%s", text, r.stdout, r.stderr)
				}
			}
		})
	}
}

// showSite is a kind whose converge runs a step on the Link b, and that may refer to a Link.
const showSite = `---
kind: Definition
metadata: { name: sites.links.example.com }
spec:
  names: { kind: Site, plural: sites }
  shorthand: sites
  lifecycle: { converge: make }
  schema: { properties: { link: { type: string, x-up1x-ref: { kind: links.example.com/Link } }, "on": { type: boolean, default: true } } }
  actions:
    - name: make
      traits: { reversibility: reversible, idempotent: true }
      steps:
        - { target: link/b, action: show, when: self.spec.on }
        - { target: host/local, action: exec, with: { args: [sh, -c, "echo ${self.metadata.name} >> shown"] } }
`

func TestOneApplyIsEnoughForWhatRunsOnAnObjectThatRendersLater(t *testing.T) {
	t.Parallel()
	w := newChain(t, strings.Replace(chainRoot, "  c: { run: echo three, from: '${refs[\"link/b\"].status.outputs.out}' }\n",
		"sites:\n  step: {}\n  ref: { link: link/b, \"on\": false }\n", 1))
	w.write("pkgs/links/up1x-package.yaml", strings.Replace(linksPackage, "  actions:\n",
		"  actions:\n    - { name: show, traits: { reversibility: reversible, idempotent: true }, steps: [{ target: host/local, action: exec, with: { args: [sh, -c, \"echo show >> shown\"] } }] }\n", 1)+showSite)
	r := w.up1x(nil, "apply")
	if r.code != 0 || !strings.Contains(r.stdout, "✓ site/step make") || !strings.Contains(r.stdout, "✓ site/ref make") || strings.Contains(r.stdout+r.stderr, "✗") {
		t.Errorf("apply = %d %q %q, want it to succeed", r.code, r.stdout, r.stderr)
	}
	data, err := os.ReadFile(filepath.Join(w.ws, "shown"))
	lines := strings.Fields(string(data))
	if slices.Sort(lines); err != nil || !slices.Equal(lines, []string{"ref", "show", "step"}) {
		t.Errorf("the converges ran %q, %v; want each once", lines, err)
	}
	if r := w.must("apply"); !strings.Contains(r.stdout, "✓ nothing to change in ") {
		t.Errorf("apply again = %q, want no changes", r.stdout)
	}
}

func TestAnApplyWaitsForNothingBehindARunThatGaveTheSame(t *testing.T) {
	t.Parallel()
	w := newChain(t, chainRoot)
	w.must("apply")
	w.write("up1x.yaml", strings.Replace(chainRoot, "echo one", "echo  one", 1))
	if r := w.must("apply"); made(r.stdout) != "link/a Succeeded" {
		t.Errorf("apply = %q, want the one that changed alone", r.stdout)
	}
}

func TestAnApplyAsJSONTellsOfTheRunsThatFollow(t *testing.T) {
	t.Parallel()
	w := newChain(t, strings.Replace(chainRoot, "echo three", "exit 3", 1))
	r := w.up1x(nil, "apply", "-o", "json")
	var res struct {
		Runs    []struct{ Target, Phase string }
		Summary struct{ Created, Failed int }
	}
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil || r.code != 1 {
		t.Fatalf("apply = %d %q %q, %v; want 1 and the answer", r.code, r.stdout, r.stderr, err)
	}
	var got []string
	for _, run := range res.Runs {
		got = append(got, run.Target+" "+run.Phase)
	}
	if want := []string{"host/local Succeeded", "link/a Succeeded", "link/b Succeeded", "link/c Failed"}; !slices.Equal(got, want) || res.Summary.Created != 5 || res.Summary.Failed != 1 {
		t.Errorf("the Runs = %q and the summary %+v, want %q", got, res.Summary, want)
	}
}

func TestAnApplyWhileAnotherOneGoesOnWaitsForTheSameRuns(t *testing.T) {
	t.Parallel()
	w := newChain(t, waits(waits(chainRoot, "two"), "three; exit 3"))
	ends := make(chan result, 1)
	go func() { ends <- w.up1x(nil, "apply") }()
	w.sees("two")
	second := w.onTerminal("apply")
	second.sees("● link/b make")
	w.write("go-two", "")
	w.sees("three")
	third := w.onTerminal("apply")
	third.sees("● link/c make")
	w.write("go-three", "")
	if r := <-ends; r.code != 1 || made(r.stdout) != "link/a Succeeded, link/b Succeeded, link/c Failed" {
		t.Errorf("apply = %d %q %q, want it to wait for the last one", r.code, r.stdout, r.stderr)
	}
	for _, p := range []*typist{second, third} {
		if code := p.ends(); code != 1 || !strings.Contains(p.plain(), "✗ link/c make") {
			t.Errorf("apply = %d, want it to wait for the last one too:\n%s", code, p.plain())
		}
	}
}

// waits returns root with the Link that echoes what waiting until the file go-<what> is there,
// once it made the file at-<what>.
func waits(root, what string) string {
	file, _, _ := strings.Cut(what, ";")
	return strings.Replace(root, "echo "+file+",", fmt.Sprintf("'touch at-%s; while ! [ -e go-%[1]s ]; do sleep 0.05; done; echo %s',", file, what), 1)
}

// sees waits until the Link that waits for go-<what> runs.
func (w *world) sees(what string) {
	w.t.Helper()
	if !eventually(func() bool { _, err := os.Stat(filepath.Join(w.ws, "at-"+what)); return err == nil }) {
		w.t.Fatalf("the Link that echoes %s does not run", what)
	}
}

func TestAnApplyDoesNotCountAConvergeThatALaterOneReplaced(t *testing.T) {
	t.Parallel()
	const root = `up1x: 1
project: { name: shop }
packages: [./pkgs/links]
links:
  a: { run: echo one }
  b: { run: 'sleep 0.5; echo ${refs["link/a"].status.outputs.out} two' }
  c: { run: echo three, from: '${refs["link/a"].status.outputs.out}', and: '${refs["link/b"].status.outputs.out}' }
`
	w := newChain(t, root)
	if r := w.must("apply"); made(r.stdout) != "link/a Succeeded, link/b Succeeded, link/c Succeeded" {
		t.Errorf("apply = %q, want each once", r.stdout)
	}
	w.write("up1x.yaml", strings.Replace(root, "echo one", "echo 1", 1))
	r := w.must("apply")
	if got := made(r.stdout); !strings.Contains(got, "link/c FailedSuperseded") || !strings.HasSuffix(got, "link/c Succeeded") || strings.Contains(r.stdout, "failed") {
		t.Errorf("apply = %q, want c to run once with what both gave", r.stdout)
	}
}

func TestAnApplyAtATerminalAsksForWhatFollows(t *testing.T) {
	t.Parallel()
	w := newChain(t, lastAsks)
	p := w.onTerminal("apply")
	p.sees(question)
	if !strings.Contains(p.plain(), "? gate/c make needs your approval") {
		t.Errorf("the question does not say what it is about:\n%s", p.plain())
	}
	p.types("y\n")
	if code := p.ends(); code != 0 || !strings.Contains(p.plain(), "✓ gate/c make") {
		t.Errorf("apply = %d, want the Gate made:\n%s", code, p.plain())
	}
}

func TestAnApplyInterruptedWhileItFollowsStopsNothing(t *testing.T) {
	t.Parallel()
	w := newChain(t, waits(chainRoot, "three"))
	p := w.onTerminal("apply")
	w.sees("three")
	p.types("\x03")
	if code := p.ends(); code != 1 || !strings.Contains(p.plain(), "goes on") {
		t.Errorf("apply = %d, want it to say that the Run goes on:\n%s", code, p.plain())
	}
	w.write("go-three", "")
	if !eventually(func() bool {
		status, _ := w.object("link/c")["status"].(map[string]any)
		out, _ := status["outputs"].(map[string]any)
		return out["out"] == "three"
	}) {
		t.Error("Link/c was not made")
	}
}

func TestAnApplyWaitsForAnAnswerToWhatFollows(t *testing.T) {
	t.Parallel()
	w := newChain(t, lastAsks)
	end := make(chan result, 1)
	go func() { end <- w.up1x(nil, "apply", "--wait", "1m") }()
	var waits string
	if !eventually(func() bool {
		var list struct {
			Items []struct{ Spec struct{ RunRef string } }
		}
		if r := w.up1x(nil, "get", "inputs", "-o", "json"); r.code != 0 || json.Unmarshal([]byte(r.stdout), &list) != nil || len(list.Items) == 0 {
			return false
		}
		waits = list.Items[0].Spec.RunRef
		return true
	}) {
		t.Fatal("nothing asks")
	}
	w.must("approve", waits)
	if r := <-end; r.code != 0 || !strings.HasSuffix(made(r.stdout), "gate/c Succeeded") {
		t.Errorf("apply = %d %q %q, want it to go on with the answer", r.code, r.stdout, r.stderr)
	}
}
