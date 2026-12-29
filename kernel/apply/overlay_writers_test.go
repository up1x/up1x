package apply_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

const (
	dbOfSize1 = "---\napiVersion: svc.example.com/v1\nkind: Db\nmetadata: { name: main }\nspec: { size: 1 }\n"

	up   = "    - name: up\n      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }\n"
	down = "    - name: down\n      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }\n"
)

// withTraits are svcFiles in which the lines action of the actions of a Db have with in
// the place of old.
func withTraits(action, old, with string) map[string]string {
	files := svcFiles()
	const db = "pkgs/svc/defs/db.yaml"
	files[db] = strings.Replace(files[db], action, strings.Replace(action, old, with, 1), 1)
	return files
}

// prompts returns what the approvals of the Run named name ask about.
func (e *runner) prompts(name string) string {
	e.t.Helper()
	e.awaiting(name)
	var out []string
	for _, ob := range e.run(name).Status.Obligations {
		in, err := e.store.Get(e.t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Input, Namespace: object.DefaultNamespace, Name: ob.Input})
		if err != nil {
			e.t.Fatal(err)
		}
		out = append(out, fmt.Sprint(in.Object.Spec["prompt"]))
	}
	return strings.Join(out, ",")
}

func TestADeleteAsksAboutAnAgentThatWroteAnOverlayOfWhatGoes(t *testing.T) {
	t.Parallel()
	db, theirs := dbOfSize1, fmt.Sprintf(works, byName1)
	mine := strings.Replace(theirs, "do: succeed", "do: succeed, note: mine", 1)
	type step struct {
		by      principal.Principal
		more    string
		noPrune bool
	}
	for name, tt := range map[string]struct {
		steps []step
		asks  bool
	}{
		"that stays":        {[]step{{upik, db, false}, {agent, db + theirs, false}, {upik, theirs, false}}, true},
		"that goes with it": {[]step{{upik, db, false}, {agent, db + theirs, false}, {upik, "", false}}, true},
		"that went before":  {[]step{{upik, db, false}, {agent, db + theirs, false}, {upik, db, false}, {upik, "", false}}, false},
		"that went before, as the prune waits for a later apply":  {[]step{{upik, db, false}, {agent, db + theirs, false}, {upik, "", true}, {upik, "", false}}, true},
		"that a person writes anew as it goes":                    {[]step{{upik, db, false}, {agent, db + theirs, false}, {upik, mine, false}}, true},
		"that a person writes anew before the delete is judged":   {[]step{{upik, db, false}, {agent, db + theirs, false}, {upik, theirs, false}, {upik, mine, false}}, true},
		"that a person writes anew before":                        {[]step{{upik, db, false}, {agent, db + theirs, false}, {upik, db + mine, false}, {upik, "", false}}, false},
		"but not about a person":                                  {[]step{{upik, db + theirs, false}, {upik, "", false}}, false},
		"but not about one that only applied what a person wrote": {[]step{{upik, db + theirs, false}, {agent, db + theirs, false}, {upik, "", false}}, false},
		"though it was there before what goes":                    {[]step{{agent, theirs, false}, {upik, theirs + db, false}, {upik, "", false}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := withTraits(down, "runsPrograms: false", "runsPrograms: true")
			without := files["up1x.yaml"]
			e := newWorkspace(t, files)
			e.trust()
			var res *apply.WorkspaceResult
			for _, s := range tt.steps {
				e.write("up1x.yaml", without+s.more)
				res = e.apply(apply.WorkspaceRequest{Principal: s.by, NoPrune: s.noPrune})
				e.ws.Current = res.Installed
				e.current.Store(res.Installed)
			}
			goes := pruneRuns(res)
			if len(goes) != 1 {
				// An earlier apply made it.
				goes = []string{fmt.Sprint(e.db("main").Object.Status["deletionRequested"])}
			}
			x := &runner{t: t, store: e.store, executor: startExecutor(t, e.store, e.current.Load, "svc", svcKinds, svcActions)}
			x.executor.Submit(goes[0])
			if tt.asks {
				if got := x.prompts(goes[0]); got != policy.PromptProgram {
					t.Errorf("the delete asks about %s, want %s", got, policy.PromptProgram)
				}
				x.approve(goes[0])
			}
			x.succeed(goes...)
			if c := x.run(goes[0]); !tt.asks && len(c.Status.Obligations) != 0 {
				t.Errorf("the delete asked for %d approvals, want none", len(c.Status.Obligations))
			}
		})
	}
}

// waitingDelete returns a Db whose spec an Overlay of by shapes, and that Overlay, as the
// delete of the Db waits for its approval. The Overlay is of the files.
func waitingDelete(t *testing.T, files map[string]string, by *principal.Principal) (e *lcEnv, db, patch object.Object, name string) {
	t.Helper()
	e = newLifecycleEnvWith(t, files)
	db, patch = e.object("Db", "main", `{"size": 1}`), resizing(t, "main")
	db.Metadata.Labels = map[string]string{"hold": "yes"}
	e.converge(db)
	if by != nil {
		res, err := e.try(apply.Request{Objects: []object.Object{patch}, Principal: *by})
		if err != nil {
			t.Fatal(err)
		}
		e.approveAll(res.Runs)
	}
	res, err := e.delete(db)
	if err != nil {
		t.Fatal(err)
	}
	e.awaiting(res.Runs[0])
	return e, db, patch, res.Runs[0]
}

// approveAll waits until the Runs named names succeeded, and approves what they ask.
func (e *lcEnv) approveAll(names []string) {
	e.t.Helper()
	for _, n := range names {
		e.eventually("run "+n+" to ask or end", func() bool {
			c := e.run(n)
			return c.Status.Phase.Final() || len(c.Status.Obligations) > 0
		})
		if !e.run(n).Status.Phase.Final() {
			e.approve(n)
		}
		e.succeeded(n)
	}
}

func TestAnActionOnWhatIsBeingDeletedAsksAboutTheAgentWhoseOverlayMadeIt(t *testing.T) {
	t.Parallel()
	e, db, patch, _ := waitingDelete(t, withTraits(up, "runsPrograms: false", "runsPrograms: true"), &agent)
	// A person writes the Overlay anew, without a patch.
	patch.Spec["patch"] = map[string]any{}
	e.apply(patch)
	e.awaiting(e.request(db, "up"))
}

func TestADeleteThatMayNotBeUndoneTellsOfTheAgentWhoseOverlayGoesToo(t *testing.T) {
	t.Parallel()
	files := withTraits(down, "reversibility: reversible, ", "")
	delete(files, "up1x.yaml")
	e, x, without := patchedEnv(t, dbOfSize1, files, nil)
	e.write("up1x.yaml", without+dbOfSize1+fmt.Sprintf(works, byName1))
	x.succeed(e.apply(apply.WorkspaceRequest{Principal: agent}).Runs...)
	e.write("up1x.yaml", without)
	goes := e.applied(x).Runs
	if got := x.prompts(goes[0]); got != policy.PromptIrreversible {
		t.Errorf("the delete asks about %s, want %s", got, policy.PromptIrreversible)
	}
	in, err := e.store.Get(t.Context(), object.Key{APIVersion: kinds.APIVersion, Kind: kinds.Input, Namespace: object.DefaultNamespace, Name: x.run(goes[0]).Status.Obligations[0].Input})
	if err != nil {
		t.Fatal(err)
	}
	if got := stringOf(t, in.Object.Spec["plan"].(map[string]any)["why"]); !strings.Contains(got, agent.String()) {
		t.Errorf("the approval is asked for as %s, want it to name %s", got, agent)
	}
}

func TestARunAfterARejectedDeleteAsksAboutTheAgentThatPatchedTheObjectMeanwhile(t *testing.T) {
	t.Parallel()
	e, db, patch, goes := waitingDelete(t, withTraits(up, "runsPrograms: false", "runsPrograms: true"), nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{patch}, Principal: agent}); err != nil {
		t.Fatal(err)
	}
	e.reject(goes)
	name := e.request(db, "up")
	e.awaiting(name)
	if spec, _ := e.plan(name)["spec"].(map[string]any); fmt.Sprint(spec["size"]) != "5" {
		t.Errorf("the approval is about %v, want what the agent wrote", spec)
	}
}

func TestARunAsksAboutTheAgentWhoseOverlayCameAsThePruneWasPutOff(t *testing.T) {
	t.Parallel()
	files := withTraits(up, "runsPrograms: false", "runsPrograms: true")
	delete(files, "up1x.yaml")
	e, x, without := patchedEnv(t, dbOfSize1, files, nil)
	e.write("up1x.yaml", without+fmt.Sprintf(works, byName1))
	e.apply(apply.WorkspaceRequest{Principal: agent, NoPrune: true})
	in := e.current.Load()
	lc := &lcEnv{runner: x, cat: in.Catalog, applier: &apply.Applier{Store: e.store, Catalog: in.Catalog, Project: in.Project, Policies: in.Policies}}
	x.awaiting(lc.request(e.db("main").Object, "up"))
}

func TestAnOverlayThatAPersonTakesOverAsItIsIsTheirs(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{true, false} {
		t.Run(fmt.Sprintf("force %t", force), func(t *testing.T) {
			t.Parallel()
			files := withTraits(down, "runsPrograms: false", "runsPrograms: true")
			const def = "pkgs/svc/defs/db.yaml"
			files[def] = strings.Replace(files[def], up, strings.Replace(up, "runsPrograms: false", "runsPrograms: true", 1), 1)
			e := newLifecycleEnvWith(t, files)
			db, patch := e.object("Db", "main", `{"size": 1}`), resizing(t, "main")
			e.converge(db)
			res, err := e.try(apply.Request{Objects: []object.Object{patch}, FieldManager: "mcp", Principal: agent, Surface: principal.MCP})
			if err != nil {
				t.Fatal(err)
			}
			e.approveAll(res.Runs)
			if res, err = e.try(apply.Request{Objects: []object.Object{patch}, Force: force}); err != nil || len(res.Runs) != 0 {
				t.Fatalf("the apply of the Overlay as it is = %+v (%v), want no Run", res, err)
			}
			again := e.request(db, "up")
			if !force {
				e.approve(again)
			}
			e.succeeded(again)
			if res, err = e.delete(db); err != nil {
				t.Fatal(err)
			}
			if !force {
				e.approve(res.Runs[0])
			}
			e.succeeded(res.Runs[0])
		})
	}
}

func TestTheCallsOfAnOrchestratorAreKeptWithTheAgentWhoseOverlayChoseThem(t *testing.T) {
	t.Parallel()
	files := callingFiles("", hasDelete)
	files["up1x.yaml"] = strings.Replace(files["up1x.yaml"], "svc.example.com/App], actions: [down]", "svc.example.com/App, svc.example.com/Flow], actions: [down]", 1)
	e := newLifecycleEnvWith(t, files)
	step := func(name string) object.Object { return e.object("Step", name, "{}") }
	flow := e.object("Flow", "main", `{"step": "mine"}`)
	flow.Metadata.Labels = map[string]string{"hold": "yes"}
	e.converge(step("mine"), step("theirs"), flow)
	res, err := e.delete(flow)
	if err != nil {
		t.Fatal(err)
	}
	e.awaiting(res.Runs[0])
	patch := overlay(t, "steps", `"name": "main"`, `{"spec": {"step": "theirs"}}`)
	patch.Spec["target"].(map[string]any)["kind"] = "Flow"
	if _, err := e.try(apply.Request{Objects: []object.Object{patch}, Principal: agent}); err != nil {
		t.Fatal(err)
	}
	e.reject(res.Runs[0])
	e.settled(e.request(flow, "run"))
	rec, _ := e.lookup(flow)
	if rec.Effective["step"] != "theirs" {
		t.Fatalf("the Flow = %v, want what its Run was judged by", rec.Effective)
	}
	if by := rec.OverlayWriters["steps"][root]; by.Principal != agent.String() {
		t.Errorf("the store says %+v wrote what patched it, want %s", rec.OverlayWriters, agent)
	}
}

// forgetOverlayWriters has the store hold the Db main as one of before it kept who wrote
// the Overlays of an object.
func (e *wsEnv) forgetOverlayWriters() {
	e.t.Helper()
	rec := e.db("main")
	if rec.OverlayWriters == nil {
		e.t.Fatal("the store does not tell who wrote the Overlays of the Db")
	}
	rec.OverlayWriters = nil
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		_, err := tx.Update(e.t.Context(), rec, nil)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func TestADeleteAsksWhenTheStoreDoesNotTellWhoWroteTheOverlays(t *testing.T) {
	t.Parallel()
	for name, overlay := range map[string]string{"without one": "", "with one": fmt.Sprintf(works, byName1)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := withTraits(down, "runsPrograms: false", "runsPrograms: true")
			delete(files, "up1x.yaml")
			e, x, without := patchedEnv(t, dbOfSize1+overlay, files, nil)
			e.forgetOverlayWriters()
			e.write("up1x.yaml", without)
			goes := e.applied(x).Runs
			if got := x.prompts(goes[0]); got != policy.PromptProgram {
				t.Errorf("the delete asks about %s, want %s", got, policy.PromptProgram)
			}
			x.approve(goes[0])
			x.succeed(goes...)
		})
	}
}

func TestAnotherUp1xTellsWhoWroteTheOverlaysOfAnOlderStore(t *testing.T) {
	t.Parallel()
	files := withTraits(down, "runsPrograms: false", "runsPrograms: true")
	e := newWorkspace(t, files)
	e.trust()
	without := files["up1x.yaml"]
	e.write("up1x.yaml", without+dbOfSize1)
	e.up1xIs("0.1.0", nil)
	e.applied(nil)
	e.write("up1x.yaml", without+dbOfSize1+fmt.Sprintf(works, byName1))
	e.apply(apply.WorkspaceRequest{Principal: agent})
	e.forgetOverlayWriters()
	// The Overlay is of before the store kept who wrote it: its revisions tell.
	patch, err := e.record(kinds.APIVersion, kinds.Overlay, "works")
	if err != nil {
		t.Fatal(err)
	}
	patch.Writers = nil
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Update(t.Context(), patch, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.up1xIs("0.2.0", nil)
	if _, err := e.ws.Installed(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]store.Writer{"works": {"": {Principal: agent.String()}}}
	if diff := cmp.Diff(want, e.db("main").OverlayWriters); diff != "" {
		t.Errorf("who wrote the Overlays of the Db (-want +got):\n%s", diff)
	}
}
