package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/up1x/up1x/cmd/up1x/internal/cli"
	"github.com/up1x/up1x/kernel/api"
	"github.com/up1x/up1x/kernel/daemon"
	"github.com/up1x/up1x/kernel/object"
)

// newStoppable is a workspace that has been applied, whose Machines have suspend.
// A Site, of a Package site, is made of two, and gives one of them its own suspend;
// a Note has none.
func newStoppable(t *testing.T) *ws {
	t.Helper()
	w := newWS(t)
	w.stoppable()
	return w
}

// stoppable makes w that of newStoppable.
func (w *ws) stoppable() {
	w.t.Helper()
	const def = "pkgs/machines/defs/machine.yaml"
	w.write(def, strings.Replace(files()[def], "size: { type: integer } } }", "size: { type: integer }, note: { type: string }, test: { type: object }, suspend: { type: boolean, default: false } } }", 1), 0o600)
	w.write("pkgs/site/up1x-package.yaml", "package: { name: site, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n", 0o600)
	w.write("pkgs/site/defs/site.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: sites.site.example.com }
spec:
  group: site.example.com
  names: { kind: Site, plural: sites, singular: site }
  owner: { compose: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { suspend: { type: boolean, default: false } } } } }]
  compose:
    - { id: web, template: { apiVersion: machines.example.com/v1, kind: Machine, spec: { size: 1, suspend: "${self.spec.suspend}" } } }
    - { id: db, template: { apiVersion: machines.example.com/v1, kind: Machine, spec: { size: 1 } } }
`, 0o600)
	w.write("pkgs/site/defs/note.yaml", `apiVersion: up1x.dev/v1alpha1
kind: Definition
metadata: { name: notes.site.example.com }
spec:
  group: site.example.com
  names: { kind: Note, plural: notes, singular: note }
  owner: { data: true }
  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object } } }]
`, 0o600)
	w.machines("m1: { size: 1 }", "m2: { size: 1 }")
	w.must("trust")
	w.must("apply")
}

// machines writes the entry file of a workspace of newStoppable, with a Site, a
// Note, and a Machine for each of specs, written <name>: <spec>.
func (w *ws) machines(specs ...string) {
	w.t.Helper()
	entry := "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines, ./pkgs/site]\n" +
		"policies: [{ name: free, kind: Machine, action: risky, allow: true }]\n" +
		"---\napiVersion: site.example.com/v1\nkind: Site\nmetadata: { name: shop }\nspec: {}\n" +
		"---\napiVersion: site.example.com/v1\nkind: Note\nmetadata: { name: n1 }\nspec: {}\n"
	for _, s := range specs {
		name, spec, _ := strings.Cut(s, ": ")
		entry += "---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: " + name + " }\nspec: " + spec + "\n"
	}
	w.write("up1x.yaml", entry, 0o600)
}

// suspended returns suspend of the effective spec of ref.
func (w *ws) suspended(ref string) bool {
	w.t.Helper()
	var r api.Rendered
	if err := json.Unmarshal([]byte(w.must("get", ref, "--rendered", "-o", "json").stdout), &r); err != nil {
		w.t.Fatal(err)
	}
	return r.Spec["suspend"] == true
}

// runsOf returns the principals of the Runs of action on the object named name,
// oldest first.
func (w *ws) runsOf(name, action string) []string {
	w.t.Helper()
	var list struct{ Items []object.Object }
	if err := json.Unmarshal([]byte(w.must("get", "runs", "-o", "json").stdout), &list); err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, r := range list.Items {
		if tgt, _ := r.Spec["target"].(map[string]any); tgt["name"] == name && r.Spec["action"] == action {
			by, _ := r.Spec["principal"].(string)
			out = append(out, by)
		}
	}
	return out
}

func TestStopLastsUntilStartOrTheNextApply(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	const stopped = "  ~ machine/m1\n      suspend: false -> true\n\n  ✓ machine/m1 apply "
	if r := w.must("stop", "machine/m1"); !strings.HasPrefix(r.stdout, stopped) || !w.suspended("machine/m1") || len(w.runsOf("m1", "apply")) != 2 {
		t.Fatalf("stop printed %q after %d converges, want %q", r.stdout, len(w.runsOf("m1", "apply")), stopped)
	}
	if r := w.must("stop", "machine/m1", "-o", "json"); !strings.Contains(r.stdout, `"changes":[],"runs":[],"summary":{`) {
		t.Errorf("stop again -o json printed %q, want no changes", r.stdout)
	}
	if out := w.must("status", "-o", "json").stdout; !strings.Contains(out, `"stopped":[{"created":"`) || strings.Count(out, `"target":"machine/m1"`) != 2 {
		t.Errorf("status -o json = %s, want m1 among those that are stopped and all", out)
	}
	if r := w.must("stop", "machine/m1"); r.stdout != "✓ nothing to change in 1 object\n" {
		t.Errorf("stop again printed %q, want no changes", r.stdout)
	}
	if out := w.must("status").stdout; !strings.Contains(out, "  - stopped\n      machine/m1\n\n") || strings.Count(out, "machine/m1") != 1 {
		t.Errorf("status printed %q, want m1 by itself", out)
	}

	// Neither a new start of the kernel nor an apply that only looks or stores
	// starts it.
	w.stopKernel()
	const (
		starts   = "  ~ machine/m1               was stopped, starts again\n      suspend: true -> false\n"
		wouldRun = "  ~ machine/m1               was stopped, starts again, runs apply\n      suspend: true -> false\n\n✓ dry run: 1 to update\n"
	)
	if r := w.must("apply", "--dry-run"); r.stdout != wouldRun || !w.suspended("machine/m1") {
		t.Errorf("apply --dry-run printed %q, want %q and it left stopped", r.stdout, wouldRun)
	}
	if r := w.must("apply", "--save-only"); !strings.HasPrefix(r.stdout, "✓ nothing to change in ") || !w.suspended("machine/m1") {
		t.Errorf("apply --save-only printed %q, want it left stopped", r.stdout)
	}
	if r := w.must("apply"); !strings.HasPrefix(r.stdout, starts) || w.suspended("machine/m1") || len(w.runsOf("m1", "apply")) != 3 {
		t.Errorf("apply printed %q after %d converges, want it started by one more", r.stdout, len(w.runsOf("m1", "apply")))
	}

	w.must("stop", "m/m1", "m/m2", "m/m1")
	if r := w.must("start", "m/m1", "m/m2"); !strings.HasPrefix(r.stdout, starts) || w.suspended("machine/m1") || w.suspended("machine/m2") {
		t.Errorf("start printed %q, want both started", r.stdout)
	}
	if r := w.must("start", "m/m1"); r.stdout != "✓ nothing to change in 1 object\n" {
		t.Errorf("start again printed %q, want no changes", r.stdout)
	}
}

func TestStopAndStartRefuseWhatTheyCannotDo(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	w.machines("m1: { size: 1, suspend: true }", "m2: { size: 1 }\n---\napiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: seen, annotations: { up1x.dev/ownership: observed } }\nspec: { size: 1 }")
	w.must("apply")
	if out := w.must("apply").stdout; out != "✓ nothing to change in 6 objects\n" || !w.suspended("machine/m1") {
		t.Errorf("apply printed %q, want m1 left stopped, as its file says", out)
	}
	const inFile = "Machine/m1: up1x.yaml writes suspend, so change it there and run up1x apply\n"
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"stop", "m/m1"}, []string{inFile, "owner: up1x.yaml"}},
		{[]string{"start", "m/m2", "m/m1"}, []string{inFile, "owner: up1x.yaml"}},
		{[]string{"stop", "note/n1"}, []string{"a Note has no field suspend"}},
		{[]string{"stop", "secret/x"}, []string{"a Secret has no field suspend"}},
		{[]string{"stop", "m/shop-db"}, []string{"Machine/shop-db is part of site/shop"}},
		{[]string{"stop", "m/seen"}, []string{"Machine/seen is only read (annotation up1x.dev/ownership: observed)"}},
		{[]string{"stop", "m/none"}, []string{"not found"}},
		{[]string{"stop"}, []string{"name the objects, or give --all"}},
		{[]string{"start", "m/m1", "--all"}, []string{"name the objects, or give --all"}},
	} {
		before := len(w.runsOf("m1", "apply"))
		r := w.up1x(opts{}, c.args...)
		for _, want := range c.want {
			if r.code != cli.ExitUsage || !strings.Contains(r.stderr, want) {
				t.Errorf("%v = %d %q, want 2 that says %q", c.args, r.code, r.stderr, want)
			}
		}
		if len(w.runsOf("m1", "apply")) != before || w.suspended("m/m2") {
			t.Errorf("%v changed something", c.args)
		}
	}

	if r := w.up1x(opts{}, "stop", "m/m1", "-o", "json"); r.code != cli.ExitUsage || !strings.Contains(r.stdout, `"reason":"FieldConflict"`) || !strings.Contains(r.stdout, `"warnings":["`+strings.TrimSpace(inFile)) {
		t.Errorf("stop -o json of one that a file stops = %d %s, want 2 and where to change it", r.code, r.stdout)
	}
	r := w.must("stop", "--all", "-o", "json")
	wantOutput(t, "changes", r.stdout)
	if !strings.Contains(r.stdout, `"updated":2,`) || !strings.Contains(r.stdout, `"skipped: `+strings.TrimSpace(inFile)+`"`) {
		t.Errorf("stop --all -o json = %s, want the two that it stops, and what it skips as warnings", r.stdout)
	}
	w.must("start", "--all")
	r = w.must("stop", "--all")
	if !w.suspended("m/m2") || !w.suspended("site/shop") || !strings.Contains(r.stdout, "skipped: "+inFile) || !strings.Contains(r.stdout, "skipped: Machine/shop-db is part of site/shop") || strings.Contains(r.stdout, "Note") {
		t.Errorf("stop --all printed %q, want it to stop m2 and the Site, and say what it skips", r.stdout)
	}
	r = w.must("start", "--all")
	if w.suspended("m/m2") || w.suspended("site/shop") || !w.suspended("m/m1") || !strings.Contains(r.stdout, "skipped: "+inFile) {
		t.Errorf("start --all printed %q, want m1 alone left stopped", r.stdout)
	}
	w.machines("m1: { size: 1, suspend: true }", "m2: { size: 1 }\n---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: off }\nspec: { target: { kind: Machine, name: m2 }, patch: { spec: { suspend: true } } }")
	w.must("apply")
	if r := w.up1x(opts{}, "start", "m/m2"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "Machine/m2 is not started, as an Overlay sets its suspend") {
		t.Errorf("start of one that an Overlay stops = %d %q, want 2 that says so", r.code, r.stderr)
	}
	if r := w.must("start", "--all"); !strings.HasSuffix(r.stdout, "✓ nothing to change\n") {
		t.Errorf("start --all again printed %q, want no changes", r.stdout)
	}
}

func TestStopAndStartFailForAnObjectThatGoesOnAsItWas(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	const overlay = "\n---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: on }\nspec: { target: { kind: Machine, name: m2 }, patch: { spec: { suspend: false } } }"
	// m3 reads an output that m1 never writes.
	w.machines("m1: { size: 1 }", "m2: { size: 1 }"+overlay, "m3: { size: \"${refs['machine/m1'].status.outputs.size}\" }")
	w.must("apply")
	r := w.up1x(opts{}, "stop", "m/m2")
	if r.code != cli.ExitUsage || !strings.Contains(r.stderr, "Machine/m2 is not stopped, as an Overlay sets its suspend") {
		t.Errorf("stop of one that an Overlay keeps on = %d %q %q, want 2 that says so", r.code, r.stdout, r.stderr)
	}
	for object, why := range map[string]string{"m/m2": "Machine/m2 is not stopped, as an Overlay", "m/m3": "Machine/m3 is not stopped yet"} {
		was := w.up1x(opts{}, "stop", object)
		r := w.up1x(opts{}, "stop", object, "-o", "json")
		wantOutput(t, "changes", r.stdout)
		if r.code != was.code || !strings.Contains(r.stdout, `"message":"`+why) {
			t.Errorf("stop %s -o json = %d %s, want %d and that it goes on", object, r.code, r.stdout, was.code)
		}
	}
	r = w.up1x(opts{}, "stop", "m/m1", "m/m3")
	if r.code != cli.ExitFailed || !strings.Contains(r.stderr, "Machine/m3 is not stopped yet") || !strings.Contains(r.stderr, "machine/m1") || strings.Contains(r.stderr, "Machine/m1 is not") || !w.suspended("m/m1") {
		t.Errorf("stop of one that waits for what it reads = %d %q %q, want 1 that says so, and m1 stopped", r.code, r.stdout, r.stderr)
	}
}

func TestOneObjectThatDoesNotRenderHoldsUpNoOtherOfStopAll(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	give := func(size string) string {
		return "m1: { size: 1, test: { do: status, status: { outputs: { size: " + size + " } } } }"
	}
	const reads = "m2: { size: \"${refs['machine/m1'].status.outputs.size}\" }"
	w.machines(give("1"), reads, "m3: { size: 1 }")
	w.must("apply")
	w.machines(give("big"), reads, "m3: { size: 1 }")
	w.up1x(opts{}, "apply")
	if out := w.must("status").stdout; !strings.Contains(out, "✗ not ready\n      machine/m2 ") {
		t.Fatalf("status = %q, want m2 not to render", out)
	}
	r := w.must("stop", "--all")
	if !strings.Contains(r.stdout, "skipped: Machine/m2 does not render: ") || w.suspended("m/m2") || !w.suspended("m/m1") || !w.suspended("m/m3") {
		t.Errorf("stop --all printed %q, want all but m2 stopped", r.stdout)
	}
	if r := w.up1x(opts{}, "stop", "m/m2"); r.code != cli.ExitUsage || !strings.Contains(r.stderr, "/spec/size") {
		t.Errorf("stop of m2 = %d %q, want 2 that says what is wrong with it", r.code, r.stderr)
	}
}

func TestACompositionThatPassesItsSuspendOnStopsItsChildThroughItsConverge(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	runs := len(w.runsOf("shop", "converge"))
	w.must("stop", "site/shop")
	if !w.suspended("m/shop-web") || w.suspended("m/shop-db") || len(w.runsOf("shop-web", "apply")) != 2 {
		t.Errorf("after stop: web %v after %d converges, db %v; want web alone stopped", w.suspended("m/shop-web"), len(w.runsOf("shop-web", "apply")), w.suspended("m/shop-db"))
	}
	if n := len(w.runsOf("shop", "converge")); n != runs+1 {
		t.Errorf("%d converges of the Site, want one more than %d", n, runs)
	}
	if r := w.must("apply"); !strings.Contains(r.stdout, "  ~ site/shop                was stopped, starts again\n") || w.suspended("m/shop-web") {
		t.Errorf("apply printed %q, want the Site and its child started", r.stdout)
	}
}

func TestStopKeepsWhatElseTheAPIWroteAndTheAllowOfAPolicyWaits(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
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
	note := object.Object{APIVersion: "machines.example.com/v1", Kind: "Machine", Metadata: object.Meta{Name: "m2"}, Spec: map[string]any{"note": "kept"}}
	if err := c.Call(t.Context(), api.MethodApply, api.ApplyParams{Objects: []object.Object{note}}, nil); err != nil {
		t.Fatal(err)
	}
	w.must("run", "m/m1", "risky")
	for _, on := range []string{"start", "apply"} {
		w.must("stop", "m/m1", "m/m2")
		if r := w.up1x(opts{}, "run", "m/m1", "risky"); r.code != cli.ExitAwaiting {
			t.Errorf("risky while stopped = %d %q, want it to await an approval in spite of the allow", r.code, r.stdout)
		}
		if on == "start" {
			w.must("start", "m/m1", "m/m2")
		} else {
			w.must("apply")
		}
		w.must("run", "m/m1", "risky")
		if out := w.must("get", "m/m2", "-o", "json").stdout; !strings.Contains(out, `"note":"kept"`) || strings.Contains(out, `"suspend"`) {
			t.Errorf("m2 after stop and %s = %s, want its note kept and no suspend", on, out)
		}
	}
}

func TestAnAgentStopsAndStartsInItsOwnName(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	for _, cmd := range []string{"stop", "start"} {
		if r := w.up1x(opts{env: []string{"CLAUDECODE=1"}}, cmd, "m/m1"); r.code != 0 {
			t.Fatalf("%s by an agent = %d %q", cmd, r.code, r.stderr)
		}
	}
	by := w.runsOf("m1", "apply")
	if len(by) != 3 || !strings.HasPrefix(by[1], "agent:") || !strings.HasPrefix(by[2], "agent:") {
		t.Errorf("the converges are of %v, want the last two of the agent", by)
	}
}

func TestAManifestCannotSayThatAChildThatItsCompositionHasIsObserved(t *testing.T) {
	t.Parallel()
	w := newStoppable(t)
	for _, says := range []string{"observed", "managed"} {
		w.write("child.yaml", "apiVersion: machines.example.com/v1\nkind: Machine\nmetadata: { name: shop-db, annotations: { up1x.dev/ownership: "+says+" } }\nspec: {}\n", 0o600)
		r := w.up1x(opts{}, "apply", "-f", "child.yaml")
		if r.code == 0 || !strings.Contains(r.stderr, "it is a child of Site/shop") {
			t.Errorf("apply -f of a child that says %s = %+v, want it refused with its parent", says, r)
		}
	}
	if out := w.must("get", "m/shop-db", "-o", "json").stdout; strings.Contains(out, "ownership") {
		t.Errorf("shop-db = %s, want it without the annotation", out)
	}
}
