package apply_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// retry makes the Run that retries the Run named old, as up1x run retry does,
// and hands it to the Executor.
func (e *lcEnv) retry(old string, fromStart bool) (string, error) {
	e.t.Helper()
	ctx := e.t.Context()
	var name string
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		prev, err := run.Get(ctx, tx, old)
		if err != nil {
			return err
		}
		t := prev.Spec.Target
		rec, err := tx.Get(ctx, object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name})
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(ctx, tx, e.cat, e.applier.Project)
		if err != nil {
			return err
		}
		res, renderErr := r.AsStored(rec.Object.Metadata.UID).Render(ctx, rec)
		req := run.Request{
			Target: rec, Render: res, RenderErr: renderErr, Principal: upik, CreatedBy: upik.String(), Surface: principal.CLI,
			Direct: true, PolicyDigest: e.applier.Policies.Digest(),
		}
		if err := req.Retry(ctx, tx, r.Env(run.Env{Policies: e.applier.Policies, Catalog: e.cat}), prev, fromStart); err != nil {
			return err
		}
		c, err := run.Create(ctx, tx, req)
		name = c.Record.Object.Metadata.Name
		return err
	})
	if err == nil {
		e.executor.Submit(name)
	}
	return name, err
}

// wantRetried retries the Run named old and fails the test unless the new Run
// ends in phase.
func (e *lcEnv) wantRetried(old string, fromStart bool, phase kinds.Phase) run.Created {
	e.t.Helper()
	name, err := e.retry(old, fromStart)
	if err != nil {
		e.t.Fatal(err)
	}
	c := e.settled(name)
	if c.Status.Phase != phase || c.Spec.RetryOf != old || c.Spec.FromStart != fromStart {
		e.t.Fatalf("retry = %s %+v spec %+v, want %s, retrying %s", c.Status.Phase, c.Status.Error, c.Spec, phase, old)
	}
	return c
}

// wantInvoked fails the test unless the tool saw the Db db and the App web of the
// Site this often.
func (e *lcEnv) wantInvoked(db, web int) {
	e.t.Helper()
	d, _ := e.child("Db", "db")
	w, _ := e.child("App", "web")
	if got, of := e.invoked(d), e.invoked(w); got != db || of != web {
		e.t.Errorf("invokes: db %d, web %d; want %d and %d", got, of, db, web)
	}
}

// wantConflict fails the test unless err is a conflict with reason.
func wantConflict(t *testing.T, err error, reason string) {
	t.Helper()
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Code != int(jsonrpc.CodeConflict) || re.Reason != reason {
		t.Errorf("retry = %v, want a conflict %s", err, reason)
	}
}

// brittleSite returns the Site shop, stored but not converged, whose web fails
// until its try succeedAt.
func (e *lcEnv) brittleSite(succeedAt string) object.Object {
	e.t.Helper()
	site := e.site("{"+dbGivesHost+`, "webTest": {"do": "flaky", "file": "`+filepath.Join(e.t.TempDir(), "tries")+`", "succeedAt": `+succeedAt+`}}`, nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{site}, SaveOnly: true}); err != nil {
		e.t.Fatal(err)
	}
	return site
}

func TestARetryOfARunOnACompositionReusesTheCallsThatSucceeded(t *testing.T) {
	t.Parallel()
	// Each time db gives for the first time the host that web reads.
	for name, start := range map[string]func(e *lcEnv, site object.Object) string{
		"an action":  func(e *lcEnv, site object.Object) string { return e.request(site, "deploy") },
		"a converge": func(e *lcEnv, site object.Object) string { return e.apply(site).Runs[0] },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, siteFiles(""))
			// The second retry reuses what the first Run did, too.
			site := e.brittleSite("3")
			old := start(e, site)
			if c := e.settled(old); c.Status.Phase != kinds.PhaseFailed {
				t.Fatalf("run = %s, want it to fail at web", c.Status.Phase)
			}
			first := e.childRuns(old)[0].Record.Object.Metadata.Name
			c := e.wantRetried(old, false, kinds.PhaseFailed)
			c = e.wantRetried(c.Record.Object.Metadata.Name, false, kinds.PhaseSucceeded)
			e.wantInvoked(1, 3)
			if len(c.Status.Calls) != 2 || c.Status.Calls[0].Run != first || c.Status.Calls[1].Run == "" {
				t.Errorf("calls = %+v, want that of db to be Run %s", c.Status.Calls, first)
			}
			if name == "a converge" {
				rec, _ := e.lookup(site)
				if converged(rec) != rec.Object.Metadata.Generation {
					t.Errorf("converged generation %d of %d", converged(rec), rec.Object.Metadata.Generation)
				}
				if again := e.apply(site); len(again.Runs) != 0 {
					t.Errorf("apply again made Runs %v", again.Runs)
				}
			}
		})
	}
}

func TestARetryOfARunOnACompositionThatCannotTellWhatItReusesIsAConflict(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		change func(e *lcEnv, site object.Object, old string)
		reason string
	}{
		"its spec changed": {func(e *lcEnv, _ object.Object, _ string) {
			changed := e.site("{"+dbGivesHost+`, "webTest": {}}`, nil)
			if _, err := e.try(apply.Request{Objects: []object.Object{changed}, SaveOnly: true}); err != nil {
				e.t.Fatal(err)
			}
		}, run.ReasonSpecChanged},
		"the Run of the call is gone": {func(e *lcEnv, _ object.Object, old string) {
			child := e.childRuns(old)[0].Record.Object
			if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
				return tx.Delete(e.t.Context(), child.Key(), child.Metadata.ResourceVersion)
			}); err != nil {
				e.t.Fatal(err)
			}
		}, run.ReasonRetryChainGone},
		"the call would run otherwise": {func(e *lcEnv, site object.Object, _ string) {
			// The effective spec stays, but the children take the label.
			site.Metadata.Labels = map[string]string{"tier": "front"}
			if _, err := e.try(apply.Request{Objects: []object.Object{site}, SaveOnly: true}); err != nil {
				e.t.Fatal(err)
			}
		}, run.ReasonStepChanged},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, siteFiles(""))
			site := e.brittleSite("2")
			old := e.request(site, "deploy")
			e.settled(old)
			db, _ := e.child("Db", "db")
			tt.change(e, site, old)
			_, err := e.retry(old, false)
			wantConflict(t, err, tt.reason)
			if !strings.Contains(err.Error(), "--from-start") {
				t.Errorf("error = %v, want it to name --from-start", err)
			}
			// The Run that is gone no longer counts.
			before := e.invoked(db)
			e.wantRetried(old, true, kinds.PhaseSucceeded)
			e.wantInvoked(before+1, 2)
		})
	}
}

func TestAKernelThatStopsDuringARedriveOfACompositionRunsNoReusedCallAgain(t *testing.T) {
	t.Parallel()
	var armed, halted atomic.Bool
	e, stop := newStoppableEnv(t, siteFiles(""), func(c run.Created, halt func()) {
		if armed.Load() && c.Spec.Target.Name == "shop-web" && halted.CompareAndSwap(false, true) {
			halt()
		}
	})
	site := e.brittleSite("2")
	old := e.request(site, "deploy")
	e.settled(old)
	armed.Store(true)
	name, err := e.retry(old, false)
	if err != nil {
		t.Fatal(err)
	}
	e.eventually("the kernel to stop", halted.Load)
	stop()
	e.restart()
	if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("retry = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
	}
	e.wantInvoked(1, 2)
}

func TestARetryReusesACallThatSucceededAfterItsParentWasCancelled(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	file := filepath.Join(t.TempDir(), "go")
	site := e.site(`{"dbTest": {"do": "wait", "file": "`+file+`"}, "webTest": {}}`, nil)
	if _, err := e.try(apply.Request{Objects: []object.Object{site}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	old := e.apply(site).Runs[0]
	e.eventually("db to run", func() bool {
		cs := e.childRuns(old)
		return len(cs) == 1 && cs[0].Status.Phase == kinds.PhaseRunning
	})
	if _, err := e.executor.Cancel(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	_, err := e.retry(old, false)
	wantConflict(t, err, run.ReasonChildNotSettled)
	// db gives its host while it runs, as its plugin would.
	db, _ := e.child("Db", "db")
	db.Object.Status = map[string]any{"outputs": map[string]any{"host": "db.local"}}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Update(t.Context(), db, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c := e.settled(e.childRuns(old)[0].Record.Object.Metadata.Name); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("db = %s, want Succeeded", c.Status.Phase)
	}
	e.wantRetried(old, false, kinds.PhaseSucceeded)
	e.wantInvoked(1, 1)
}

func TestARedriveOfACompositionHasTheOutputsOfTheCallsThatItReuses(t *testing.T) {
	t.Parallel()
	files := svcFiles()
	files["pkgs/svc/defs/db.yaml"] = strings.Replace(files["pkgs/svc/defs/db.yaml"], "    - name: up\n",
		"    - name: up\n      outputs: { type: object, properties: { ok: { type: boolean } } }\n", 1)
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "tries: { type: string }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: succeed } } } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: { test: { do: flaky, file: \"${self.spec.tries}\", succeedAt: 2 } } } }\n"+
			"  actions:\n    - name: deploy\n      calls: [{ id: first, child: db, action: up }, { id: second, child: web, action: up }]\n"+
			"      outputs: { ok: \"${calls.first.outputs.ok}\" }\n")
	e := newLifecycleEnvWith(t, files)
	crew := e.object("Crew", "shop", `{"tries": "`+filepath.Join(t.TempDir(), "tries")+`"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{crew}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	old := e.request(crew, "deploy")
	e.settled(old)
	if c := e.wantRetried(old, false, kinds.PhaseSucceeded); c.Status.Outputs["ok"] != true {
		t.Errorf("outputs = %v, want those of the call that is reused", c.Status.Outputs)
	}
	e.wantInvoked(1, 2)
}

func TestARunOnACompositionWhoseRetryWasCancelledIsNotRetriedWhileACallOfThatRuns(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	dir := t.TempDir()
	dbFile, webFile := filepath.Join(dir, "db"), filepath.Join(dir, "web")
	site := e.site(`{"dbTest": {"do": "wait", "file": "`+dbFile+`"}, "webTest": {"do": "wait", "file": "`+webFile+`"}}`, nil)
	first := e.apply(site).Runs[0]
	// cancelled cancels the Run named name once its call of kind and id runs.
	cancelled := func(name, target string) (child string) {
		e.eventually(target+" to run", func() bool {
			for _, c := range e.childRuns(name) {
				if c.Spec.Target.Name == target && c.Status.Phase == kinds.PhaseRunning {
					child = c.Record.Object.Metadata.Name
				}
			}
			return child != ""
		})
		if _, err := e.executor.Cancel(t.Context(), name); err != nil {
			t.Fatal(err)
		}
		return child
	}
	db := cancelled(first, "shop-db")
	rec, _ := e.child("Db", "db")
	rec.Object.Status = map[string]any{"outputs": map[string]any{"host": "db.local"}}
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Update(t.Context(), rec, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	touch(t, dbFile)
	e.settled(db)
	second, err := e.retry(first, false)
	if err != nil {
		t.Fatal(err)
	}
	web := cancelled(second, "shop-web")
	for _, old := range []string{first, second} {
		for _, fromStart := range []bool{false, true} {
			_, err := e.retry(old, fromStart)
			wantConflict(t, err, run.ReasonChildNotSettled)
		}
	}
	touch(t, webFile)
	e.settled(web)
	_, err = e.retry(first, false)
	wantConflict(t, err, run.ReasonRetriedSince)
	e.wantRetried(second, false, kinds.PhaseSucceeded)
	e.wantInvoked(1, 1)
}

func TestACallOfACompositionIsNotRetriedAlone(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	old := e.request(e.brittleSite("2"), "deploy")
	e.settled(old)
	for _, c := range e.childRuns(old) {
		if c.Status.Phase == kinds.PhaseSucceeded {
			continue
		}
		_, err := e.retry(c.Record.Object.Metadata.Name, false)
		wantConflict(t, err, run.ReasonNotRetryable)
	}
	e.wantRetried(old, false, kinds.PhaseSucceeded)
	e.wantInvoked(1, 2)
}

func TestARedriveWithOtherInputsReusesNoCallThatTookThem(t *testing.T) {
	t.Parallel()
	files := svcFiles()
	for _, name := range []string{"db", "app"} {
		def := "pkgs/svc/defs/" + name + ".yaml"
		files[def] = strings.Replace(files[def], "    - name: up\n",
			"    - name: up\n      inputs: { type: object, properties: { customer: { type: string } } }\n", 1)
	}
	inputs := "      inputs: { type: object, properties: { customer: { type: string } } }\n"
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "tries: { type: string }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: succeed } } } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: { test: { do: flaky, file: \"${self.spec.tries}\", succeedAt: 9 } } } }\n"+
			"  actions:\n    - name: bill\n"+inputs+"      calls: [{ id: invoice, child: db, action: up }, { id: notify, child: web, action: up }]\n")
	files["pkgs/svc/defs/firm.yaml"] = composedKind("Firm", "firms", "tries: { type: string }",
		"    - { id: crew, template: { apiVersion: svc.example.com/v1, kind: Crew, spec: { tries: \"${self.spec.tries}\" } } }\n"+
			"  actions:\n    - name: bill\n"+inputs+"      calls: [{ id: all, child: crew, action: bill, with: { customer: \"${inputs.customer}\" } }]\n")
	for kind, db := range map[string]string{"Crew": "shop-db", "Firm": "shop-crew-db"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, files)
			obj := e.object(kind, "shop", `{"tries": "`+filepath.Join(t.TempDir(), "tries")+`"}`)
			if _, err := e.try(apply.Request{Objects: []object.Object{obj}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			// bill makes a Run as an orchestrator does for a step, which retries that
			// named old when it is given.
			bill := func(customer, old string) run.Created {
				t.Helper()
				var name string
				if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
					rec, err := tx.Get(t.Context(), obj.Key())
					if err != nil {
						return err
					}
					r, err := apply.NewRenderer(t.Context(), tx, e.cat, e.applier.Project)
					if err != nil {
						return err
					}
					res, err := r.Render(t.Context(), rec)
					if err != nil {
						return err
					}
					c, err := run.Create(t.Context(), tx, run.Request{
						Target: rec, Render: res, Action: "bill", Inputs: map[string]any{"customer": customer}, RetryOf: old,
						Principal: upik, CreatedBy: upik.String(), Surface: principal.CLI, PolicyDigest: e.applier.Policies.Digest(),
					})
					name = c.Record.Object.Metadata.Name
					return err
				}); err != nil {
					t.Fatal(err)
				}
				e.executor.Submit(name)
				return e.settled(name)
			}
			invoice := object.Object{APIVersion: svcAPI, Kind: "Db", Metadata: object.Meta{Name: db}}
			invoices := func() int {
				rec, _ := e.lookup(invoice)
				return e.invoked(rec)
			}
			old := bill("A", "").Record.Object.Metadata.Name
			c := bill("B", old)
			if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonStepChanged {
				t.Errorf("redrive for B = %s %+v, want Failed %s", c.Status.Phase, c.Status.Error, run.ReasonStepChanged)
			}
			if n := len(e.childRuns(c.Record.Object.Metadata.Name)); n != 0 || invoices() != 1 {
				t.Errorf("the redrive for B made %d child Runs, and %d invoices are out; want none and 1", n, invoices())
			}
			// The same inputs reuse the invoice; the notification fails again.
			if c = bill("A", old); c.Status.Error == nil || c.Status.Error.Reason != run.ReasonCallFailed || invoices() != 1 {
				t.Errorf("redrive for A = %s %+v with %d invoices, want it to fail at the notification with 1", c.Status.Phase, c.Status.Error, invoices())
			}
		})
	}
}

func TestARedriveChecksWhatItReusesAgainAfterItsApproval(t *testing.T) {
	t.Parallel()
	files := svcFiles()
	files["pkgs/svc/defs/crew.yaml"] = composedKind("Crew", "crews", "tries: { type: string }",
		"    - { id: first, template: { apiVersion: svc.example.com/v1, kind: App, spec: { db: db/box, test: { do: succeed } } } }\n"+
			"    - { id: second, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: flaky, file: \"${self.spec.tries}\", succeedAt: 2 } } } }\n"+
			"  actions:\n    - { name: deploy, calls: [{ id: one, child: first, action: up }, { id: two, child: second, action: up }] }\n")
	e := newLifecycleEnvWith(t, files)
	e.converge(e.object("Db", "box", `{"size": 1}`))
	crew := e.object("Crew", "shop", `{"tries": "`+filepath.Join(t.TempDir(), "tries")+`"}`)
	crew.Metadata.Labels = map[string]string{"ask": "yes"}
	if _, err := e.try(apply.Request{Objects: []object.Object{crew}, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	old := e.request(crew, "deploy")
	e.approve(old)
	e.settled(old)
	name, err := e.retry(old, false)
	if err != nil {
		t.Fatal(err)
	}
	e.awaiting(name)
	// What the first call refers to changes while nobody has approved.
	e.converge(e.object("Db", "box", `{"size": 2}`))
	e.approve(name)
	c := e.settled(name)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonStepChanged {
		t.Errorf("retry = %s %+v, want Failed %s", c.Status.Phase, c.Status.Error, run.ReasonStepChanged)
	}
	if n := len(e.childRuns(name)); n != 0 {
		t.Errorf("the retry made %d child Runs, want none", n)
	}
}

func TestARetryOfARunOnACompositionThatDoesNotTellItsSpecRunsFromTheStart(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnvWith(t, siteFiles(""))
	site := e.brittleSite("2")
	old := e.request(site, "deploy")
	c := e.settled(old)
	rec, _ := e.lookup(site)
	// As one that an older kernel made, of the generation there is.
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		c.Status.EffectiveDigest, c.Status.Generation = "", rec.Object.Metadata.Generation
		return c.Save(t.Context(), tx)
	}); err != nil {
		t.Fatal(err)
	}
	_, err := e.retry(old, false)
	wantConflict(t, err, run.ReasonSpecChanged)
	e.wantRetried(old, true, kinds.PhaseSucceeded)
	e.wantInvoked(2, 2)
}
