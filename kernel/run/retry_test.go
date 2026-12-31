package run_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// retry creates the Run that retries the Run named old, as up1x run retry
// does, and hands a new one to the Executor.
func (e *execEnv) retry(old string, fromStart bool) (run.Created, error) {
	e.t.Helper()
	return e.retryWith(old, fromStart, nil)
}

// retryWith is retry with the rendering of the target changed by edit
// first, when it is given.
func (e *execEnv) retryWith(old string, fromStart bool, edit func(*render.Result)) (run.Created, error) {
	e.t.Helper()
	ctx := e.t.Context()
	var c run.Created
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		prev, err := run.Get(ctx, tx, old)
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(ctx, tx, e.ws.Catalog, render.Project{})
		if err != nil {
			return err
		}
		t := prev.Spec.Target
		target, err := tx.Get(ctx, object.Key{APIVersion: t.APIVersion, Kind: t.Kind, Namespace: object.DefaultNamespace, Name: t.Name})
		if err != nil {
			return err
		}
		res, err := r.Render(ctx, target)
		if err != nil {
			return err
		}
		if edit != nil {
			edit(res)
		}
		p := principal.User("budi")
		req := run.Request{
			Target: target, Render: res, Principal: p, CreatedBy: p.String(), Surface: principal.CLI,
			Direct: true, PolicyDigest: e.set.Digest(),
		}
		if err := req.Retry(ctx, tx, r.Env(run.Env{Policies: e.set, Catalog: e.ws.Catalog}), prev, fromStart); err != nil {
			return err
		}
		c, err = run.Create(ctx, tx, req)
		return err
	})
	if err == nil && !c.Existing {
		e.executor.Submit(c.Record.Object.Metadata.Name)
	}
	return c, err
}

// invoiceFlow stores a Flow that issues an invoice, which takes effect once
// as a line in a file, and then sends a notification, which fails at its
// tries before try sentAt, with the text "paid" in its spec. It returns the
// Flow and both files.
func invoiceFlow(t *testing.T, e *execEnv, a *apply.Applier, sentAt string) (f, invoice store.Record, issued, sent string) {
	t.Helper()
	dir := t.TempDir()
	issued, sent = filepath.Join(dir, "issued"), filepath.Join(dir, "sent")
	invoice = e.step("invoice", `{"do": "flaky", "file": "`+issued+`", "succeedAt": 1}`)
	e.step("notify", `{"do": "flaky", "file": "`+sent+`", "succeedAt": `+sentAt+`}`)
	f = e.mustFlow(a, steps(`"text": "paid"`, "issue:invoice:once", "notify:notify:once"))
	return f, invoice, issued, sent
}

func TestARetryOfAnOrchestratorWhoseSpecChangedIsAConflictAndIssuesNothingAgain(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, invoice, issued, _ := invoiceFlow(t, e, a, "2")
	old := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	e.mustFlow(a, steps(`"text": "paid, thank you"`, "issue:invoice:once", "notify:notify:once"))
	_, err := e.retry(old, false)
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Code != -32018 || re.Reason != run.ReasonSpecChanged {
		t.Fatalf("retry = %v, want -32018 %s", err, run.ReasonSpecChanged)
	}
	if n := lines(t, issued); n != 1 {
		t.Errorf("the invoice was issued %d times, want once", n)
	}
	if n := len(e.runsOn(invoice)); n != 1 {
		t.Errorf("the invoice has %d Runs, want 1", n)
	}
}

func TestARetryHasTheTimeoutThatTheRunItRetriesWasGiven(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, _, _, _ := invoiceFlow(t, e, a, "2")
	old := e.awaitPhase(e.submit(f, "run", runOptions{timeoutMs: 60000}), kinds.PhaseFailed).Record.Object.Metadata.Name
	for _, fromStart := range []bool{false, true} {
		c, err := e.retry(old, fromStart)
		if err != nil {
			t.Fatal(err)
		}
		if c = e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseSucceeded); c.Spec.TimeoutMs != 60000 {
			t.Errorf("timeoutMs of a retry with fromStart %t = %d, want the 60000 of the Run it retries", fromStart, c.Spec.TimeoutMs)
		}
	}
}

func TestARedriveReusesTheStepsThatSucceededAndRunsTheOneThatFailed(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, invoice, issued, sent := invoiceFlow(t, e, a, "3")
	first := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	// The first redrive fails at the notification again; the second, a
	// retry of the first, still reuses the invoice of the first Run.
	old := first
	var c run.Created
	for _, want := range []kinds.Phase{kinds.PhaseFailed, kinds.PhaseSucceeded} {
		var err error
		if c, err = e.retry(old, false); err != nil {
			t.Fatal(err)
		}
		c = e.awaitPhase(c.Record.Object.Metadata.Name, want)
		if c.Spec.RetryOf != old || c.Spec.FromStart {
			t.Errorf("retry spec = %+v, want retryOf %s", c.Spec, old)
		}
		old = c.Record.Object.Metadata.Name
	}
	if n := lines(t, issued); n != 1 {
		t.Errorf("the invoice was issued %d times, want once", n)
	}
	if n := lines(t, sent); n != 3 {
		t.Errorf("the notification was tried %d times, want 3", n)
	}
	runs := e.runsOn(invoice)
	if len(runs) != 1 || runs[0].Spec.ParentRun != first {
		t.Errorf("runs of the invoice = %d, want the one of %s", len(runs), first)
	}

	_, err := e.retry(c.Record.Object.Metadata.Name, false)
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != run.ReasonNotRetryable {
		t.Errorf("retry of a Run that succeeded = %v, want %s", err, run.ReasonNotRetryable)
	}
}

func TestARedriveWhoseSucceededStepWouldRunOtherwiseIsAConflict(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, invoice, issued, _ := invoiceFlow(t, e, a, "2")
	old := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	ctx := t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, invoice.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Spec = map[string]any{"test": map[string]any{"do": "flaky", "file": issued, "succeedAt": 1, "amount": 2}}
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.retry(old, false)
	if err != nil {
		t.Fatal(err)
	}
	c = e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseFailed)
	if c.Status.Error.Code != -32018 || c.Status.Error.Reason != run.ReasonStepChanged {
		t.Errorf("error = %+v, want -32018 %s", c.Status.Error, run.ReasonStepChanged)
	}
	if n := lines(t, issued); n != 1 {
		t.Errorf("the invoice was issued %d times, want once", n)
	}
}

func TestARetryFromTheStartRunsEveryStepAndEachAsksForItsOwnApproval(t *testing.T) {
	policies := "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: approve-once }\nspec:\n" +
		"  match: { kinds: [flows.example.com/Step], actions: [once] }\n" +
		"  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	e, a := newFlowEnv(t, policies)
	e.start()
	f, invoice, issued, sent := invoiceFlow(t, e, a, "2")
	old := e.approveUntil(e.submit(f, "run", runOptions{}), kinds.PhaseFailed)
	e.mustFlow(a, steps(`"text": "paid, thank you"`, "issue:invoice:once", "notify:notify:once"))
	c, err := e.retry(old.Record.Object.Metadata.Name, true)
	if err != nil {
		t.Fatal(err)
	}
	approved := e.approveUntil(c.Record.Object.Metadata.Name, kinds.PhaseSucceeded)
	if !approved.Spec.FromStart || approved.Spec.RetryOf != old.Record.Object.Metadata.Name {
		t.Errorf("retry spec = %+v, want fromStart and retryOf", approved.Spec)
	}
	if n := lines(t, issued); n != 2 {
		t.Errorf("the invoice was issued %d times, want twice", n)
	}
	if n := lines(t, sent); n != 2 {
		t.Errorf("the notification was tried %d times, want 2", n)
	}
	for _, r := range e.runsOn(invoice) {
		if len(r.Status.Obligations) != 1 || !r.Status.Obligations[0].Satisfied {
			t.Errorf("Run %s of the invoice has obligations %+v, want its own approval", r.Record.Object.Metadata.Name, r.Status.Obligations)
		}
	}
}

// approveUntil approves the Run named parent and every child of it that awaits
// its approvals, until the parent is in phase.
func (e *execEnv) approveUntil(parent string, phase kinds.Phase) run.Created {
	e.t.Helper()
	deadline := time.Now().Add(patience)
	for {
		c := e.get(parent)
		if c.Status.Phase == phase {
			return c
		}
		if c.Status.Phase.Final() {
			e.t.Fatalf("run %s is %s %+v, not %s", parent, c.Status.Phase, c.Status.Error, phase)
		}
		for _, k := range append(e.children(parent), c) {
			if s := run.StateOf(k.Status); s.Phase == kinds.PhaseAwaitingInput && s.Awaiting == run.AwaitingObligations {
				for i := range k.Status.Obligations {
					e.approveInput(k.Record.Object.Metadata.Name, i)
				}
			}
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("run %s is %s, not %s", parent, e.get(parent).Status.Phase, phase)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// wantConflict fails the test unless err is -32018 with reason.
func wantConflict(t *testing.T, err error, reason string) {
	t.Helper()
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Code != -32018 || re.Reason != reason {
		t.Fatalf("retry = %v, want -32018 %s", err, reason)
	}
}

func TestARetryWhileAChildOfTheRunHasNotSettledIsAConflict(t *testing.T) {
	for _, how := range []string{"unknown", "unsettled"} {
		t.Run(how, func(t *testing.T) {
			e, a := newFlowEnv(t, "")
			e.start()
			f, invoice, issued, _ := invoiceFlow(t, e, a, "2")
			old := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
			e.stop()
			ctx := t.Context()
			child := e.runsOn(invoice)[0].Record.Object.Metadata.Name
			err := e.store.Tx(ctx, func(tx *store.Tx) error {
				c, err := run.Get(ctx, tx, child)
				if err != nil {
					return err
				}
				if how == "unknown" {
					c.Status.Phase = kinds.PhaseUnknown
				} else {
					c.Record.Object.Metadata.Labels[run.LabelSettle] = run.SettlePending
				}
				return c.Save(ctx, tx)
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = e.retry(old, how == "unsettled")
			wantConflict(t, err, run.ReasonChildNotSettled)
			if n := lines(t, issued); n != 1 {
				t.Errorf("the invoice was issued %d times, want once", n)
			}
		})
	}
}

func TestARedriveWhoseEffectiveSpecChangedWithoutANewGenerationIsAConflict(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, _, issued, _ := invoiceFlow(t, e, a, "2")
	old := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	// As an Overlay or a value of the Project would, the effective spec
	// changes while the stored object, and its generation, do not.
	_, err := e.retryWith(old, false, func(res *render.Result) {
		test, _ := res.Spec["test"].(map[string]any)
		test["text"] = "paid, thank you"
	})
	wantConflict(t, err, run.ReasonSpecChanged)
	if n := lines(t, issued); n != 1 {
		t.Errorf("the invoice was issued %d times, want once", n)
	}
}

func TestARedriveWhoseEarlierRunIsGoneIsAConflict(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, _, issued, _ := invoiceFlow(t, e, a, "3")
	first := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed)
	second, err := e.retry(first.Record.Object.Metadata.Name, false)
	if err != nil {
		t.Fatal(err)
	}
	second = e.awaitPhase(second.Record.Object.Metadata.Name, kinds.PhaseFailed)
	ctx := t.Context()
	err = e.store.Tx(ctx, func(tx *store.Tx) error {
		cur, err := run.Get(ctx, tx, first.Record.Object.Metadata.Name)
		if err != nil {
			return err
		}
		return tx.Delete(ctx, cur.Record.Object.Key(), cur.Record.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.retry(second.Record.Object.Metadata.Name, false)
	wantConflict(t, err, run.ReasonRetryChainGone)
	if n := lines(t, issued); n != 1 {
		t.Errorf("the invoice was issued %d times, want once", n)
	}
}

func TestARedriveReusesAStepThatSucceededAtItsSecondTry(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	dir := t.TempDir()
	issued, sent := filepath.Join(dir, "issued"), filepath.Join(dir, "sent")
	invoice := e.step("invoice", `{"do": "flaky", "file": "`+issued+`", "succeedAt": 2}`)
	e.step("notify", `{"do": "flaky", "file": "`+sent+`", "succeedAt": 2}`)
	f := e.mustFlow(a, steps("", "issue:invoice:do:1", "notify:notify:once"))
	old := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	c, err := e.retry(old, false)
	if err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseSucceeded)
	if n := lines(t, issued); n != 2 {
		t.Errorf("the invoice was tried %d times, want 2: its second try succeeded", n)
	}
	if n := len(e.runsOn(invoice)); n != 2 {
		t.Errorf("the invoice has %d Runs, want the 2 of the first Run", n)
	}
}

func TestARetryOfARunWhoseTargetWasMadeAgainIsRefused(t *testing.T) {
	e, _ := newFlowEnv(t, "")
	e.start()
	target := e.step("x", `{"do": "fail"}`)
	old := e.awaitPhase(e.submit(target, "do", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	ctx := t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		cur, err := tx.Get(ctx, target.Object.Key())
		if err != nil {
			return err
		}
		return tx.Delete(ctx, cur.Object.Key(), cur.Object.Metadata.ResourceVersion)
	})
	if err != nil {
		t.Fatal(err)
	}
	e.step("x", `{"do": "fail"}`)
	_, err = e.retry(old, false)
	wantConflict(t, err, run.ReasonNotRetryable)
}

// invoicing are the steps of a Flow, as its spec, that issue an invoice, which
// takes effect once as a line in the file issued, and then send a notification,
// which fails before its try sentAt, as a line in sent.
func invoicing(t *testing.T, e *execEnv, action, sentAt string) (spec, issued, sent string) {
	t.Helper()
	dir := t.TempDir()
	issued, sent = filepath.Join(dir, "issued"), filepath.Join(dir, "sent")
	e.step("invoice", `{"do": "flaky", "file": "`+issued+`", "succeedAt": 1}`)
	e.step("notify", `{"do": "flaky", "file": "`+sent+`", "succeedAt": `+sentAt+`}`)
	return steps("", "issue:invoice:"+action, "notify:notify:"+action), issued, sent
}

// calling is the spec of a Flow whose one step, inner, runs action on the object
// name of kind, with extra members of the step.
func calling(kind, name, action, extra string) string {
	return `{"test": {"do": "orchestrate", "steps": [{"id": "inner", "target": {"apiVersion": "flows.example.com/v1", "kind": "` + kind + `", "name": "` + name + `"}, "action": "` + action + `"` + extra + `}]}}`
}

// applyFlow applies the Flow name with spec.
func applyFlow(t *testing.T, e *execEnv, a *apply.Applier, name, spec string) {
	t.Helper()
	g := kerneltest.Object(t, e.ws.Catalog, "flows.example.com/Flow", name, spec)
	g.Metadata.UID = ""
	if _, err := a.Apply(t.Context(), apply.Request{Objects: []object.Object{g}, FieldManager: "cli", Principal: principal.User("budi"), SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
}

// nestedFlows applies a Flow g that issues an invoice and then sends a
// notification that fails before its try sentAt, and the Flow f that runs g as its one step.
// It returns f and the files of invoicing.
func nestedFlows(t *testing.T, e *execEnv, a *apply.Applier, sentAt string) (f store.Record, issued, sent string) {
	t.Helper()
	spec, issued, sent := invoicing(t, e, "once", sentAt)
	applyFlow(t, e, a, "g", spec)
	return e.mustFlow(a, calling("Flow", "g", "run", "")), issued, sent
}

func TestARedriveRunsNoStepAgainThatSucceededWithinAStep(t *testing.T) {
	// crew returns the Crew c whose action go calls own, which does what own
	// says, and then its Flow, whose spec is flow.
	crew := func(e *execEnv, own, flow string) store.Record {
		return e.objectOf("flows.example.com/Crew", "c", `{"own": `+own+`, "flow": `+strings.TrimSuffix(strings.TrimPrefix(flow, `{"test": `), "}")+`}`)
	}
	for name, tt := range map[string]struct {
		// make stores the objects, and returns the one to run action on and the files
		// of what may take effect once and of what fails twice.
		make   func(e *execEnv, a *apply.Applier) (rec store.Record, issued, sent string)
		action string
	}{
		"a Flow that runs a Flow": {func(e *execEnv, a *apply.Applier) (store.Record, string, string) {
			return nestedFlows(e.t, e, a, "3")
		}, "run"},
		"a Flow that runs a Composition": {func(e *execEnv, a *apply.Applier) (store.Record, string, string) {
			dir := e.t.TempDir()
			issued, sent := filepath.Join(dir, "issued"), filepath.Join(dir, "sent")
			e.step("notify", `{"do": "flaky", "file": "`+sent+`", "succeedAt": 3}`)
			crew(e, `{"do": "flaky", "file": "`+issued+`", "succeedAt": 1}`, steps("", "notify:notify:once"))
			return e.mustFlow(a, calling("Crew", "c", "go", "")), issued, sent
		}, "run"},
		"a Composition that runs a Flow": {func(e *execEnv, _ *apply.Applier) (store.Record, string, string) {
			spec, issued, sent := invoicing(e.t, e, "once", "3")
			return crew(e, `{"do": "succeed"}`, spec), issued, sent
		}, "go"},
	} {
		t.Run(name, func(t *testing.T) {
			files := flowFiles("")
			files["pkgs/machines/defs/crew.yaml"] = crewDefinition("once")
			e, a := newFlowEnvOf(t, files)
			e.start()
			rec, issued, sent := tt.make(e, a)
			old := e.approveUntil(e.submit(rec, tt.action, runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
			e.awaitIdle()
			// The second retry reuses what the first Run did, too.
			for _, want := range []kinds.Phase{kinds.PhaseFailed, kinds.PhaseSucceeded} {
				c, err := e.retry(old, false)
				if err != nil {
					t.Fatal(err)
				}
				name := e.approveUntil(c.Record.Object.Metadata.Name, want).Record.Object.Metadata.Name
				e.awaitIdle()
				if inner := e.children(name); len(inner) != 1 || inner[0].Spec.RetryOf == "" {
					t.Errorf("children of the retry = %+v, want one that retries that of %s", inner, old)
				}
				old = name
			}
			if i, s := lines(t, issued), lines(t, sent); i != 1 || s != 3 {
				t.Errorf("the invoice was issued %d times and the notification sent %d, want 1 and 3", i, s)
			}
		})
	}
}

func TestARedriveOfAFlowWhoseFailedStepChangedIsAConflict(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, issued, sent := nestedFlows(t, e, a, "2")
	parent := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	e.awaitIdle()
	applyFlow(t, e, a, "g", steps(`"text": "paid"`, "issue:invoice:once", "notify:notify:once"))
	_, err := e.retry(parent, false)
	wantConflict(t, err, run.ReasonSpecChanged)
	if i, s := lines(t, issued), lines(t, sent); i != 1 || s != 1 {
		t.Errorf("the invoice was issued %d times and the notification sent %d, want once each", i, s)
	}
	c, err := e.retry(parent, true)
	if err != nil {
		t.Fatal(err)
	}
	e.awaitPhase(c.Record.Object.Metadata.Name, kinds.PhaseSucceeded)
	if n := lines(t, issued); n != 2 {
		t.Errorf("the invoice was issued %d times, want again from the start", n)
	}
}

func TestATryOfAStepInTheSameRunIsNoRedrive(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	spec, issued, _ := invoicing(t, e, "do", "2")
	applyFlow(t, e, a, "g", spec)
	f := e.mustFlow(a, calling("Flow", "g", "run", `, "retries": 1`))
	parent := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseSucceeded).Record.Object.Metadata.Name
	tries := e.children(parent)
	if len(tries) != 2 || tries[0].Spec.RetryOf != "" || tries[1].Spec.RetryOf != "" {
		t.Errorf("tries of the step = %+v, want two that retry no Run", tries)
	}
	if n := lines(t, issued); n != 2 {
		t.Errorf("the invoice was issued %d times, want once by each try", n)
	}
}

func TestARetryWhileADescendantOfTheRunHasNotEndedIsAConflict(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, _, _ := nestedFlows(t, e, a, "2")
	parent := e.submit(f, "run", runOptions{})
	e.awaitPhase(parent, kinds.PhaseFailed)
	e.awaitIdle()
	inner := e.children(parent)[0].Record.Object.Metadata.Name
	// A grandchild that still runs, as a step of the inner Flow would.
	hang := e.submit(e.step("hang", `{"do": "hang"}`), "do", runOptions{})
	e.awaitPhase(hang, kinds.PhaseRunning)
	ctx := t.Context()
	if err := e.store.Tx(ctx, func(tx *store.Tx) error {
		c, err := run.Get(ctx, tx, hang)
		if err != nil {
			return err
		}
		rec := c.Record
		rec.Object.Spec["parentRun"] = inner
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: "test"})
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.executor.Cancel(context.WithoutCancel(ctx), hang) })
	for _, fromStart := range []bool{false, true} {
		_, err := e.retry(parent, fromStart)
		if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != run.ReasonChildNotSettled {
			t.Errorf("retry (from the start %v) = %v, want %s", fromStart, err, run.ReasonChildNotSettled)
		}
	}
}

func TestARetryOfAStepOfAnOrchestratorIsRefused(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	f, _, _ := nestedFlows(t, e, a, "2")
	parent := e.submit(f, "run", runOptions{})
	e.awaitPhase(parent, kinds.PhaseFailed)
	e.awaitIdle()
	inner := e.children(parent)[0].Record.Object.Metadata.Name
	_, err := e.retry(inner, false)
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != run.ReasonNotRetryable || !strings.Contains(re.Message, "retry the parent Run") {
		t.Errorf("retry of a step = %v, want %s", err, run.ReasonNotRetryable)
	}
}

func TestARunIsRetriedOnlyThroughItsLatestRetry(t *testing.T) {
	for name, fromStart := range map[string]bool{"a redrive": false, "a retry from the start": true} {
		t.Run(name, func(t *testing.T) {
			e, a := newFlowEnv(t, "")
			e.start()
			dir := t.TempDir()
			b, c := filepath.Join(dir, "b"), filepath.Join(dir, "c")
			e.step("a", `{"do": "succeed"}`)
			e.step("b", `{"do": "flaky", "file": "`+b+`", "succeedAt": 2}`)
			e.step("c", `{"do": "flaky", "file": "`+c+`", "succeedAt": 2}`)
			f := e.mustFlow(a, steps("", "one:a:once", "two:b:once", "three:c:once"))
			nameOf := func(c run.Created) string { return c.Record.Object.Metadata.Name }
			first := nameOf(e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed))
			retried, err := e.retry(first, fromStart)
			if err != nil {
				t.Fatal(err)
			}
			second := nameOf(e.awaitPhase(nameOf(retried), kinds.PhaseFailed))
			// Only a latest Run that may be retried is worth a hint to retry it.
			refused := func(old, latest string, again bool) {
				t.Helper()
				_, err := e.retry(old, false)
				wantConflict(t, err, run.ReasonRetriedSince)
				if msg := err.Error(); !strings.Contains(msg, latest) || !strings.Contains(msg, "--from-start") || strings.Contains(msg, "retry that one") != again {
					t.Errorf("error = %v, want it to name Run %s, with a hint to retry that: %t", err, latest, again)
				}
			}
			refused(first, second, true)
			retried, err = e.retry(second, false)
			if err != nil {
				t.Fatal(err)
			}
			third := nameOf(e.awaitPhase(nameOf(retried), kinds.PhaseSucceeded))
			// The same request again names the Run that it made.
			if again, err := e.retry(second, false); err != nil || !again.Existing || nameOf(again) != third {
				t.Errorf("the same retry again = %s %v, want Run %s", nameOf(again), err, third)
			}
			refused(first, third, false)
			if i, j := lines(t, b), lines(t, c); i != 2 || j != 2 {
				t.Errorf("b ran %d times and c %d, want 2 each", i, j)
			}
		})
	}
}

func TestARetryThatRunsIsReturnedAndKeepsOthersOfItsFamilyAway(t *testing.T) {
	e, a := newFlowEnv(t, "")
	e.start()
	dir := t.TempDir()
	file := filepath.Join(dir, "go")
	e.step("a", `{"do": "flaky", "file": "`+filepath.Join(dir, "a")+`", "succeedAt": 2}`)
	e.step("b", `{"do": "wait", "file": "`+file+`"}`)
	f := e.mustFlow(a, steps("", "one:a:once", "two:b:once"))
	first := e.awaitPhase(e.submit(f, "run", runOptions{}), kinds.PhaseFailed).Record.Object.Metadata.Name
	retried, err := e.retry(first, false)
	if err != nil {
		t.Fatal(err)
	}
	second := retried.Record.Object.Metadata.Name
	e.waitFor(file + ".started")
	if again, err := e.retry(first, false); err != nil || again.Record.Object.Metadata.Name != second {
		t.Errorf("the same retry again = %s %v, want Run %s", again.Record.Object.Metadata.Name, err, second)
	}
	_, err = e.retry(first, true)
	wantConflict(t, err, run.ReasonChildNotSettled)
	e.touch(file)
	e.awaitPhase(second, kinds.PhaseSucceeded)
}
