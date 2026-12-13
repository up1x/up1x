package run_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

func wantCode(t *testing.T, err error, code int, reason string) {
	t.Helper()
	re, ok := errors.AsType[*run.Error](err)
	if !ok {
		t.Fatalf("error = %v (%T), want a *run.Error", err, err)
	}
	if re.Code != code || re.Reason != reason {
		t.Fatalf("error = %d %s (%v), want %d %s", re.Code, re.Reason, err, code, reason)
	}
}

// finish sets the phase of the Run c.
func finish(t *testing.T, e *env, c run.Created, phase kinds.Phase) {
	t.Helper()
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		rec, err := tx.Get(t.Context(), c.Record.Object.Key())
		if err != nil {
			return err
		}
		rec.Object.Status["phase"] = string(phase)
		_, err = tx.Update(t.Context(), rec, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCreateWritesAPendingRunWithDefaults(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	c := e.mustCreate(t, e.request(t, web, "deploy"))
	if c.Status.Phase != kinds.PhasePending || c.Status.Attempt != 1 || !strings.HasPrefix(c.Status.Digest, "sha256:") {
		t.Errorf("status = %+v", c.Status)
	}
	if c.Spec.Inputs["strategy"] != "rolling" || c.Spec.IdempotencyKey != c.Record.Object.Metadata.Name {
		t.Errorf("spec = %+v", c.Spec)
	}
	got, err := e.store.Get(t.Context(), c.Record.Object.Key())
	if err != nil {
		t.Fatal(err)
	}
	back, err := run.Decode(got)
	if err != nil || back.Spec.Principal != "user:budi" || back.Spec.Surface != "cli" {
		t.Errorf("stored run = %+v, %v", back.Spec, err)
	}
}

func TestExplicitKeyRetryReturnsTheSameRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Key = "release-7"
	first := e.mustCreate(t, req)
	again := e.mustCreate(t, req)
	if !again.Existing || again.Record.Object.Metadata.Name != first.Record.Object.Metadata.Name {
		t.Fatalf("retry made %s, want %s", again.Record.Object.Metadata.Name, first.Record.Object.Metadata.Name)
	}
	finish(t, e, first, kinds.PhaseSucceeded)
	if c := e.mustCreate(t, req); !c.Existing {
		t.Error("a Succeeded Run is not returned for its key")
	}
	finish(t, e, first, kinds.PhaseFailed)
	if c := e.mustCreate(t, req); c.Existing {
		t.Error("a Failed Run is returned for its key")
	}
}

func TestSameKeyFromAnotherPrincipalIsItsOwnRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Key = "release-7"
	first := e.mustCreate(t, req)
	req.Principal = principal.Agent("budi")
	if c := e.mustCreate(t, req); c.Existing || c.Record.Object.Metadata.Name == first.Record.Object.Metadata.Name {
		t.Error("another principal got the Run of the first")
	}
}

func TestSameKeyOnAnotherTargetIsItsOwnRun(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	api := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "api", `{"image": "nginx"}`)
	a := e.request(t, web, "deploy")
	a.Key = "k"
	b := e.request(t, api, "deploy")
	b.Key = "k"
	e.mustCreate(t, a)
	if c := e.mustCreate(t, b); c.Existing {
		t.Error("the key of another target matched")
	}
}

func TestSameKeyWithOtherInputsIsAConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Key = "release-7"
	e.mustCreate(t, req)
	req.Inputs = map[string]any{"strategy": "recreate"}
	_, err := e.create(t, req)
	wantCode(t, err, run.CodeConflict, run.ReasonInputsChanged)
}

func TestDryRunIsNeverADedupResult(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Key = "release-7"
	req.DryRun = true
	preview := e.mustCreate(t, req)
	if again := e.mustCreate(t, req); again.Existing {
		t.Error("a dry run was deduplicated")
	}
	req.DryRun = false
	if done := e.mustCreate(t, req); done.Existing || done.Record.Object.Metadata.Name == preview.Record.Object.Metadata.Name {
		t.Error("the real Run returned the dry run")
	}
}

func TestReadActionIsNeverDeduplicated(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "status")
	req.Key = "k"
	e.mustCreate(t, req)
	if c := e.mustCreate(t, req); c.Existing {
		t.Error("a read Run was deduplicated")
	}
}

func TestChildKeyReplaysWhateverThePhase(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Direct = false
	req.ParentRun = "parent"
	req.Internal = "parent/web"
	first := e.mustCreate(t, req)
	finish(t, e, first, kinds.PhaseFailed)
	if c := e.mustCreate(t, req); !c.Existing {
		t.Error("the child of the same parent is not replayed after it failed")
	}
	// A caller cannot enter the namespace of internal keys.
	caller := e.request(t, web, "deploy")
	caller.Key = "parent/web"
	if c := e.mustCreate(t, caller); c.Existing {
		t.Error("a key of a caller matched an internal key")
	}
}

func TestDepthSixIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Depth = run.MaxDepth
	e.mustCreate(t, req)
	req.Depth = run.MaxDepth + 1
	_, err := e.create(t, req)
	wantCode(t, err, run.CodeDenied, run.ReasonDepthExceeded)
	if run.ChildDepth(2, true) != 2 || run.ChildDepth(2, false) != 3 {
		t.Error("ChildDepth")
	}
}

func TestLongKeyIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Key = strings.Repeat("k", run.MaxKeyLen+1)
	_, err := e.create(t, req)
	wantCode(t, err, run.CodeInvalidInput, run.ReasonInvalidKey)
}

func TestDirectRunOfTheLifecycleDeleteIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	_, err := e.create(t, e.request(t, web, "remove"))
	wantCode(t, err, run.CodeDenied, run.ReasonLifecycleAction)
	req := e.request(t, web, "remove")
	req.Direct = false
	req.CreatedBy = "kernel"
	e.mustCreate(t, req)
	e.mustCreate(t, e.request(t, web, "deploy"))
}

func TestInputsAreCheckedAgainstTheirSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Inputs = map[string]any{"strategy": true}
	_, err := e.create(t, req)
	wantCode(t, err, run.CodeInvalidInput, run.ReasonInvalidInputs)
	_, err = e.create(t, e.request(t, web, "nope"))
	wantCode(t, err, run.CodeInvalidInput, run.ReasonUnknownAction)
}

func TestInterfaceActionResolvesToTheImplementor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ch := kerneltest.Object(t, e.ws.Catalog, "telegram.example.dev/TelegramChannel", "ops", `{"chat": "x"}`)
	req := e.request(t, ch, "send")
	req.Inputs = map[string]any{"text": "hi"}
	c := e.mustCreate(t, req)
	if c.Spec.Action != "send-message" || c.Spec.Implements == nil || c.Spec.Implements.Action != "send" || c.Spec.Implements.Interface != "notify.up1x.dev/v1" {
		t.Errorf("spec = %+v, implements %+v", c.Spec, c.Spec.Implements)
	}
}

func TestRunOnAnObjectThatDoesNotRenderIsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "${refs['database/main'].status.outputs.host}"}`)
	_, err := kerneltest.Render(t, e.renderer, render.Input{Object: web, Owners: kerneltest.RootOwned(web)})
	if _, ok := errors.AsType[*render.NotReadyError](err); !ok {
		t.Fatalf("render = %v, want a *render.NotReadyError", err)
	}
	req := e.request(t, kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "x", `{}`), "deploy")
	req.Render, req.RenderErr = nil, err
	_, err = e.create(t, req)
	wantCode(t, err, run.CodeInvalidInput, render.ReasonRefsNotReady)
}

func TestObjectMadeAgainWithTheSameNameIsAnotherTarget(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	old := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, old, "deploy")
	req.Key = "release-7"
	first := e.mustCreate(t, req)
	again := old
	again.Metadata.UID = "uid-web-2"
	req2 := e.request(t, again, "deploy")
	req2.Key = "release-7"
	second := e.mustCreate(t, req2)
	if second.Existing || second.Spec.Target.UID != "uid-web-2" || first.Spec.Target.UID != "uid-web" {
		t.Errorf("first %+v, second %+v", first.Spec.Target, second.Spec.Target)
	}
}

func TestDedupLabelHidesTheKey(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	web := kerneltest.Object(t, e.ws.Catalog, "web.example.com/Service", "web", `{"image": "nginx"}`)
	req := e.request(t, web, "deploy")
	req.Key = "secret-release-name"
	c := e.mustCreate(t, req)
	l := c.Record.Object.Metadata.Labels
	if l[run.LabelTarget] != "uid-web" || l[run.LabelDedup] == "" || strings.Contains(l[run.LabelDedup], "secret") || len(l[run.LabelDedup]) > 63 {
		t.Errorf("labels = %v", l)
	}
	if c.Status.Traits.Effect != kinds.EffectWrite {
		t.Errorf("frozen traits = %+v", c.Status.Traits)
	}
}
