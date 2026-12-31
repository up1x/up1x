package run_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// mayCreate grants the plugin machines run/create on Machines.
var mayCreate = []string{"runs:create:machines.example.com/Machine"}

func newCreateEnv(t *testing.T, permissions []string, files map[string]string) *execEnv {
	t.Helper()
	if files == nil {
		files = machineFiles()
	}
	e := newExecEnvWith(t, execSetup{files: files, kinds: []string{"Machine"}, actions: execActionNames, permissions: permissions})
	e.start()
	return e
}

// webRef names the Machine web.
func webRef() map[string]any {
	return map[string]any{"apiVersion": "machines.example.com/v1", "kind": "Machine", "name": "web"}
}

// create runs action read on host, whose plugin calls run/create as req
// says, and returns what the call gave: the Run it made, or the code and
// reason of the refusal.
func (e *execEnv) create(host store.Record, req map[string]any, o runOptions) map[string]any {
	e.t.Helper()
	inputs := map[string]any{"do": "create", "create": req}
	maps.Copy(inputs, o.inputs)
	o.inputs = inputs
	name := e.submit(host, "read", o)
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	return c.Status.Outputs
}

// made returns the Run that the outputs of create name.
func (e *execEnv) made(out map[string]any) run.Created {
	e.t.Helper()
	name, _ := out["run"].(string)
	if name == "" {
		e.t.Fatalf("run/create made no Run: %v", out)
	}
	return e.get(name)
}

func wantCreateRefused(t *testing.T, out map[string]any, code, reason string) {
	t.Helper()
	if got, _ := out["code"].(json.Number); string(got) != code || out["reason"] != reason {
		t.Fatalf("run/create gave %v, want code %s and reason %s", out, code, reason)
	}
}

// setBy sets the spec of the Machine named name again, as by.
func (e *execEnv) setBy(name, by string) {
	e.t.Helper()
	ctx := e.t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		obj := kerneltest.Object(e.t, e.ws.Catalog, "machines.example.com/Machine", name, "")
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		rec.Object.Spec = map[string]any{"size": json.Number("2")}
		return e.write(ctx, tx, &rec, &store.Author{Principal: by, FieldManager: render.FieldManagerRootFiles})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

func TestAControllerRunIsAtDepthZeroCausedByTheLastApplyWithoutID(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host, web := e.machine("ctl", ""), e.machine("web", "")
	out := e.create(host, map[string]any{"target": webRef(), "action": "run", "onBehalfOf": "machine/web", "outside": true}, runOptions{})
	c := e.made(out)
	s := c.Spec
	if s.Depth != 0 || s.Principal != "user:budi" || s.CreatedBy != "plugin:machines" || s.Surface != "controller" || s.OnBehalfOf != "machine/web" || s.ParentRun != "" {
		t.Errorf("spec = %+v, want depth 0, user:budi, plugin:machines, controller, machine/web and no parent", s)
	}
	if s.CausedBy == nil || s.CausedBy.Apply == nil || s.CausedBy.Apply.ID != "" || s.CausedBy.Apply.Principal != "user:budi" || s.CausedBy.Apply.Revision < 1 {
		t.Errorf("causedBy = %+v, want apply by user:budi with a revision and no id", s.CausedBy)
	}
	if s.Target.UID != web.Object.Metadata.UID {
		t.Errorf("target = %+v, want web", s.Target)
	}
	e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseSucceeded)
}

func TestRunCreateOnBehalfOfAKindThePluginDoesNotOwnIsDenied(t *testing.T) {
	t.Parallel()
	files := gadgetFiles()
	e := newCreateEnv(t, mayCreate, files)
	host := e.machine("ctl", "")
	e.machine("web", "")
	for _, outside := range []bool{false, true} {
		out := e.create(host, map[string]any{"target": webRef(), "action": "run", "onBehalfOf": "gadget/g", "outside": outside}, runOptions{})
		wantCreateRefused(t, out, "-32010", run.ReasonNotOwner)
	}
}

func TestRunCreateWithTheWildcardPermissionIsAllowed(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, []string{"runs:create:*"}, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	out := e.create(host, map[string]any{"target": webRef(), "action": "read"}, runOptions{})
	e.awaitPhase(e.made(out).Record.Object.Metadata.Name, kinds.PhaseSucceeded)
}

func TestADryRunFromRunCreateRunsToTheEnd(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	out := e.create(host, map[string]any{"target": webRef(), "action": "run", "dryRun": true}, runOptions{})
	c := e.awaitPhase(e.made(out).Record.Object.Metadata.Name, kinds.PhaseSucceeded)
	if !c.Spec.DryRun || c.Status.Plan == nil {
		t.Errorf("dryRun %v, plan %v; want a dry run with its plan", c.Spec.DryRun, c.Status.Plan)
	}
}

func TestRunCreateOnBehalfOfAMissingObjectIsNotFound(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	for _, outside := range []bool{false, true} {
		out := e.create(host, map[string]any{"target": webRef(), "action": "run", "onBehalfOf": "machine/gone", "outside": outside}, runOptions{})
		wantCreateRefused(t, out, "-32019", "NotFound")
	}
}

func TestRunCreateResolvesATargetWrittenAsAReference(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host, web := e.machine("ctl", ""), e.machine("web", "")
	for _, ref := range []string{"machine/web", "machine.machines.example.com/web"} {
		out := e.create(host, map[string]any{"target": ref, "action": "run", "onBehalfOf": "machine/web", "outside": true}, runOptions{})
		if c := e.made(out); c.Spec.Target.UID != web.Object.Metadata.UID {
			t.Errorf("target %s gave a Run for %+v, want web", ref, c.Spec.Target)
		}
	}
	for _, ref := range []string{"machine/gone", "nokind/web"} {
		out := e.create(host, map[string]any{"target": ref, "action": "run", "onBehalfOf": "machine/web", "outside": true}, runOptions{})
		wantCreateRefused(t, out, "-32019", "NotFound")
	}
}

func TestAChildRunTakesTheOriginPrincipalOfItsParentOneDeeper(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	out := e.create(host, map[string]any{"target": webRef(), "action": "read"}, runOptions{agent: true})
	s := e.made(out).Spec
	if s.Depth != 1 || s.Principal != "agent:budi" || s.CreatedBy != "plugin:machines" || s.Surface != "cli" || s.ParentRun == "" || s.CausedBy != nil {
		t.Errorf("spec = %+v, want depth 1, agent:budi, plugin:machines, cli, a parent and no causedBy", s)
	}
}

func TestNestedRunCreateBeyondDepthFiveIsRefused(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	// Each Run makes a child that makes the next: six levels below the
	// first Run.
	inner := map[string]any{"do": "succeed"}
	for range 5 {
		inner = map[string]any{"do": "create", "create": map[string]any{"target": webRef(), "action": "read", "inputs": inner}}
	}
	out := e.create(host, map[string]any{"target": webRef(), "action": "read", "inputs": inner}, runOptions{})
	for depth := 1; depth <= 5; depth++ {
		c := e.made(out)
		if c.Spec.Depth != depth {
			t.Fatalf("Run %s is at depth %d, want %d", c.Record.Object.Metadata.Name, c.Spec.Depth, depth)
		}
		out = e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseSucceeded).Status.Outputs
	}
	wantCreateRefused(t, out, "-32010", run.ReasonDepthExceeded)
}

func TestRunCreateWithoutThePermissionForTheKindIsDenied(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, []string{"runs:create:other.example.com/Machine"}, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	out := e.create(host, map[string]any{"target": webRef(), "action": "run"}, runOptions{})
	wantCreateRefused(t, out, "-32010", run.ReasonMissingPermission)
}

func TestRunCreateOutsideARunWithoutOnBehalfOfIsInvalid(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	out := e.create(host, map[string]any{"target": webRef(), "action": "run", "outside": true}, runOptions{})
	wantCreateRefused(t, out, "-32602", "InvalidParams")
}

func TestAControllerRunForAnObjectAnAgentSetIsTheAgents(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	e.setBy("web", "agent:budi")
	out := e.create(host, map[string]any{"target": webRef(), "action": "risky", "onBehalfOf": "machine/web", "outside": true}, runOptions{})
	c := e.made(out)
	if c.Spec.Principal != "agent:budi" || c.Spec.CausedBy.Apply.Principal != "agent:budi" {
		t.Fatalf("principal %s, causedBy %+v; want agent:budi", c.Spec.Principal, c.Spec.CausedBy.Apply)
	}
	// The default of agents asks the owner before an irreversible write.
	e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseAwaitingInput)
}

func TestAProgramIsAskedAboutWhenAnAgentWroteWhatMakesTheRun(t *testing.T) {
	t.Parallel()
	const person, agent = "user:budi", "agent:budi"
	for name, tt := range map[string]struct {
		// ctl and web are who set the Machines last.
		ctl, web string
		// outside makes the Run as a controller of web that repairs it, and else the Run is
		// a child of one on ctl.
		outside, asks bool
	}{
		"a repair of what a person wrote":        {person, person, true, false},
		"a repair of what an agent wrote":        {person, agent, true, true},
		"a child of a Run on what a person set":  {person, person, false, false},
		"a child of a Run on what an agent set":  {agent, person, false, true},
		"a child, on what an agent wrote itself": {person, agent, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := machineFiles()
			files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "packages:", "traits: [{ kind: Machine, action: run, set: { runsPrograms: true } }]\npackages:", 1)
			e := newCreateEnv(t, mayCreate, files)
			host := e.machine("ctl", "")
			e.machine("web", "")
			e.setBy("ctl", tt.ctl)
			e.setBy("web", tt.web)
			req := map[string]any{"target": webRef(), "action": "run"}
			if tt.outside {
				req["outside"], req["onBehalfOf"] = true, "machine/web"
			}
			made := e.made(e.create(host, req, runOptions{})).Record.Object.Metadata.Name
			if !tt.asks {
				e.awaitPhase(made, kinds.PhaseSucceeded)
				return
			}
			e.awaitPhase(made, kinds.PhaseAwaitingInput)
			if in := e.input(made + "-0"); in.Spec.Prompt != policy.PromptProgram {
				t.Errorf("it asks with %q, want %s", in.Spec.Prompt, policy.PromptProgram)
			}
		})
	}
}

func TestAControllerGetsItsRunBackUntilItEnds(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", "")
	file := filepath.Join(t.TempDir(), "go")
	req := map[string]any{"target": webRef(), "action": "run", "onBehalfOf": "machine/web", "outside": true, "inputs": map[string]any{"do": "wait", "file": file}}
	first := e.create(host, req, runOptions{})
	second := e.create(host, req, runOptions{})
	if second["run"] != first["run"] || second["existing"] != true {
		t.Fatalf("second run/create gave %v, want Run %v again", second, first["run"])
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(first["run"].(string), kinds.PhaseSucceeded)
	third := e.create(host, req, runOptions{})
	if third["run"] == first["run"] || third["existing"] == true {
		t.Fatalf("run/create after the Run ended gave %v, want a new Run", third)
	}
}

func TestAControllerRunThatDidNotSucceedIsNotMadeAgainForAWhile(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		action string
		inputs map[string]any
		phase  kinds.Phase
	}{
		"failed": {"run", map[string]any{"do": "fail"}, kinds.PhaseFailed},
		"denied": {"free", nil, kinds.PhaseDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := machineFiles()
			files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-free }\nspec:\n  match: { actions: [free] }\n  decision: deny\n"
			e := newCreateEnv(t, mayCreate, files)
			host := e.machine("ctl", "")
			e.machine("web", `{"size": 1}`)
			ask := func(action string) map[string]any {
				t.Helper()
				return e.create(host, map[string]any{"target": webRef(), "action": action, "onBehalfOf": "machine/web", "outside": true, "inputs": tt.inputs}, runOptions{})
			}
			first := ask(tt.action)
			e.awaitPhase(e.made(first).Record.Object.Metadata.Name, tt.phase)
			e.clock.add(9 * time.Minute)
			if again := ask(tt.action); again["run"] != first["run"] || again["existing"] != true {
				t.Errorf("9 minutes later run/create gave %v, want the Run that ended, %v", again, first["run"])
			}
			if other := ask("read"); other["existing"] == true {
				t.Errorf("run/create of another action gave %v, want a new Run", other)
			}
			e.clock.add(2 * time.Minute)
			second := ask(tt.action)
			if second["existing"] == true {
				t.Errorf("11 minutes later run/create gave %v, want a new Run", second)
			}
			e.awaitPhase(e.made(second).Record.Object.Metadata.Name, tt.phase)
			e.resize("web", 2)
			if third := ask(tt.action); third["existing"] == true {
				t.Errorf("run/create for another generation gave %v, want a new Run", third)
			}
		})
	}
}

func TestAControllerRunThatWentStaleIsMadeAgainAtOnce(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	e.machine("web", `{"size": 1}`)
	req := map[string]any{"target": webRef(), "action": "risky", "onBehalfOf": "machine/web", "outside": true}
	first := e.create(host, req, runOptions{})
	e.awaitPhase(first["run"].(string), kinds.PhaseAwaitingInput)
	// Another version of its Package leaves the generation of the object as it is.
	f := machineFiles()
	f["pkgs/machines/bin/plugin"] = "#!/bin/sh\n# the next version\n"
	e.upgraded.Store(kerneltest.Install(t, f).Catalog)
	if err := e.executor.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(first["run"].(string), kinds.PhaseStale)
	e.upgraded.Store(nil)
	if second := e.create(host, req, runOptions{}); second["run"] == first["run"] || second["existing"] == true {
		t.Errorf("run/create after the Run went stale gave %v, want a new Run", second)
	}
}

func TestAControllerRunWaitsForTheConvergeOfTheGeneration(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	web := e.machine("web", "")
	file := filepath.Join(t.TempDir(), "go")
	converge := e.submit(web, "apply", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
	e.awaitPhase(converge, kinds.PhaseRunning)
	out := e.create(host, map[string]any{"target": webRef(), "action": "read", "onBehalfOf": "machine/web", "outside": true}, runOptions{})
	wantCreateRefused(t, out, "-32012", run.ReasonConvergePending)
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(converge, kinds.PhaseSucceeded)
}

func TestADenyForTheOriginPrincipalDeniesARunAPluginMakes(t *testing.T) {
	t.Parallel()
	files := machineFiles()
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: no-free }\nspec:\n  match: { principals: [\"user:budi\"], actions: [free] }\n  decision: deny\n"
	e := newCreateEnv(t, mayCreate, files)
	host := e.machine("ctl", "")
	e.machine("web", "")
	for _, outside := range []bool{false, true} {
		out := e.create(host, map[string]any{"target": webRef(), "action": "free", "onBehalfOf": "machine/web", "outside": outside}, runOptions{})
		e.awaitPhase(e.made(out).Record.Object.Metadata.Name, kinds.PhaseDenied)
	}
}

func TestAChildRunOnATargetItsAncestorHoldsFailsAtOnce(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	web := e.machine("web", "")
	file := filepath.Join(t.TempDir(), "go")
	parent := e.submit(web, "run", runOptions{inputs: map[string]any{
		"do": "create", "wait": file, "create": map[string]any{"target": webRef(), "action": "run"},
	}})
	var child string
	e.await(parent, "making its child", func(run.State) bool {
		for _, c := range e.runsOn(web) {
			if c.Spec.ParentRun == parent {
				child = c.Record.Object.Metadata.Name
			}
		}
		return child != ""
	})
	c := e.awaitPhase(child, kinds.PhaseFailed)
	if c.Status.Error == nil || c.Status.Error.Reason != run.ReasonHeldByAncestor || c.Status.Error.Code != run.CodeLocked || c.Status.Error.Retryable {
		t.Errorf("error = %+v, want -32012 HeldByAncestor, not retryable", c.Status.Error)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(parent, kinds.PhaseSucceeded)
}

// runsOn returns the Runs on the target rec.
func (e *execEnv) runsOn(rec store.Record) []run.Created {
	e.t.Helper()
	var out []run.Created
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		page, err := tx.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run, Labels: map[string]string{run.LabelTarget: rec.Object.Metadata.UID}})
		if err != nil {
			return err
		}
		for _, r := range page.Items {
			c, err := run.Decode(r)
			if err != nil {
				return err
			}
			out = append(out, c)
		}
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// gadgetFiles are machineFiles with the Package gadgets, whose plugin
// owns the kind Gadget.
func gadgetFiles() map[string]string {
	files := machineFiles()
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "packages: [./pkgs/machines]", "packages: [./pkgs/machines, ./pkgs/gadgets]", 1)
	files["pkgs/gadgets/up1x-package.yaml"] = "package: { name: gadgets, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Gadget], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n"
	files["pkgs/gadgets/bin/plugin"] = "#!/bin/sh\n"
	files["pkgs/gadgets/defs/gadget.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: gadgets.gadgets.example.com }\nspec:\n" +
		"  group: gadgets.example.com\n  names: { kind: Gadget, plural: gadgets, singular: gadget }\n" +
		"  owner: { plugin: gadgets }\n" +
		"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
		"      schema:\n        spec: { type: object }\n        status: { type: object }\n" +
		"  actions:\n    - name: run\n      traits: { effect: write, reversibility: reversible, privilege: user }\n"
	return files
}

func TestRunCreateRefusesTheDeleteAndTheAdoptOfTheLifecycle(t *testing.T) {
	t.Parallel()
	files := machineFiles()
	def := "pkgs/machines/defs/machine.yaml"
	files[def] = strings.Replace(files[def], "lifecycle: { converge: apply }", "lifecycle: { converge: apply, delete: free, adopt: batch }", 1)
	e := newCreateEnv(t, mayCreate, files)
	host, web := e.machine("ctl", ""), e.machine("web", "")
	for _, action := range []string{"free", "batch"} {
		out := e.create(host, map[string]any{"target": webRef(), "action": action}, runOptions{})
		wantCreateRefused(t, out, "-32010", run.ReasonLifecycleAction)
	}
	if runs := e.runsOn(web); len(runs) != 0 {
		t.Fatalf("run/create made %d Runs for the delete and the adopt, want none", len(runs))
	}
	if _, err := e.store.Get(t.Context(), web.Object.Key()); err != nil {
		t.Fatalf("web after the refusals: %v", err)
	}
	out := e.create(host, map[string]any{"target": webRef(), "action": "apply"}, runOptions{})
	e.awaitPhase(e.made(out).Record.Object.Metadata.Name, kinds.PhaseSucceeded)
}

func TestAControllerConvergesNoObservedObject(t *testing.T) {
	t.Parallel()
	e := newCreateEnv(t, mayCreate, nil)
	host := e.machine("ctl", "")
	web := e.machine("web", "")
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, web.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Metadata.Annotations = map[string]string{object.AnnotationOwnership: string(object.Observed)}
		_, err = tx.Update(ctx, rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	req := map[string]any{"target": webRef(), "action": "apply", "onBehalfOf": "machine/web", "outside": true}
	wantCreateRefused(t, e.create(host, req, runOptions{}), "-32010", run.ReasonObserved)
	// A dry run and another action are no converge.
	req["dryRun"] = true
	e.made(e.create(host, req, runOptions{}))
	delete(req, "dryRun")
	req["action"] = "read"
	e.made(e.create(host, req, runOptions{}))
}
