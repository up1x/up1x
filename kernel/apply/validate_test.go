package apply_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/packages"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

// asker is a ValidateFunc that records what it is asked and answers with
// answer, which refuses an object whose image is bad when it is nil.
type asker struct {
	asked  []string
	answer func(p plugin.ValidateParams) (plugin.ValidateResult, error)
}

func (a *asker) validate(_ context.Context, name string, p plugin.ValidateParams) (plugin.ValidateResult, error) {
	a.asked = append(a.asked, name+" "+p.Object.Kind+"/"+p.Object.Metadata.Name)
	if a.answer != nil {
		return a.answer(p)
	}
	if p.Object.Spec["image"] == "bad" {
		return plugin.ValidateResult{Problems: []plugin.Problem{{Field: "/spec/image", Message: "no such image"}}}, nil
	}
	return plugin.ValidateResult{}, nil
}

// installed is a workspace whose Packages the kernel installed, and whose
// applies a asks about the objects they write.
func installed(t *testing.T, a *asker) *wsEnv {
	t.Helper()
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	res := e.apply(apply.WorkspaceRequest{})
	e.ws.Current = res.Installed
	e.ws.Validate = a.validate
	return e
}

// overlayEntry patches the image of the built-in Host local.
func overlayEntry(image string) string {
	return devEntry + "---\napiVersion: up1x.dev/v1alpha1\nkind: Overlay\nmetadata: { name: image }\nspec:\n  target: { kind: Host, name: local }\n  patch: { spec: { image: " + image + " } }\n"
}

// image returns the image of the Host local as the store holds it.
func (e *wsEnv) image() any {
	e.t.Helper()
	rec, err := e.record(hostAPI, "Host", "local")
	if err != nil {
		e.t.Fatal(err)
	}
	return rec.Effective["image"]
}

func TestAnOverlayThatMakesAnObjectInvalidIsRefused(t *testing.T) {
	a := &asker{}
	e := installed(t, a)
	e.write("up1x.yaml", overlayEntry("bad"))
	_, err := e.try(apply.WorkspaceRequest{})
	ae := refused(t, err, apply.ReasonInvalidSpec)
	if d, _ := ae.Details.(apply.ValidationDetails); d.Plugin != "dev" || len(d.Problems) != 1 || d.Problems[0].Field != "/spec/image" {
		t.Errorf("details = %+v", ae.Details)
	}
	if !slices.Contains(a.asked, "dev Host/local") {
		t.Errorf("asked %v, want the plugin dev about Host/local", a.asked)
	}
	if got := e.image(); got != "local" {
		t.Errorf("image = %v; the refused change was stored", got)
	}
	e.write("up1x.yaml", overlayEntry("good"))
	e.apply(apply.WorkspaceRequest{})
	if got := e.image(); got != "good" {
		t.Errorf("image = %v, want good", got)
	}
}

func TestObjectsOfAPackageThisApplyInstallsAreNotValidated(t *testing.T) {
	e := newWorkspace(t, wsFiles(devEntry))
	e.trust()
	a := &asker{answer: func(plugin.ValidateParams) (plugin.ValidateResult, error) {
		return plugin.ValidateResult{}, fmt.Errorf("start plugin dev: %w", plugin.ErrNoSuchPlugin)
	}}
	e.ws.Validate = a.validate
	e.apply(apply.WorkspaceRequest{})
	if len(a.asked) != 0 {
		t.Errorf("asked %v, want none: the plugin does not run yet", a.asked)
	}
}

func TestObjectsOfAPackageThisApplyChangesAreNotValidated(t *testing.T) {
	a := &asker{}
	e := installed(t, a)
	// The Package the kernel runs is another version than the files have.
	var old []*packages.Package
	for _, p := range e.ws.Current.Packages {
		q := *p
		q.Digest = "sha256:old"
		old = append(old, &q)
	}
	e.ws.Current.Packages = old
	e.write("up1x.yaml", overlayEntry("bad"))
	e.apply(apply.WorkspaceRequest{})
	if len(a.asked) != 0 {
		t.Errorf("asked %v, want none: the plugin that runs knows the old version", a.asked)
	}
}

func TestAMissingPluginOfAnInstalledPackageRefusesTheApply(t *testing.T) {
	e := installed(t, &asker{answer: func(plugin.ValidateParams) (plugin.ValidateResult, error) {
		return plugin.ValidateResult{}, fmt.Errorf("start plugin dev: %w", plugin.ErrNoSuchPlugin)
	}})
	e.write("up1x.yaml", overlayEntry("good"))
	_, err := e.try(apply.WorkspaceRequest{})
	refused(t, err, apply.ReasonValidationFailed)
	if got := e.image(); got != "local" {
		t.Errorf("image = %v; the change was stored unchecked", got)
	}
}

func TestAWorkspaceApplyIsRefusedWhenAPluginFailsToAnswer(t *testing.T) {
	e := installed(t, &asker{answer: func(plugin.ValidateParams) (plugin.ValidateResult, error) {
		return plugin.ValidateResult{}, context.DeadlineExceeded
	}})
	e.write("up1x.yaml", overlayEntry("good"))
	_, err := e.try(apply.WorkspaceRequest{})
	refused(t, err, apply.ReasonValidationFailed)
	if got := e.image(); got != "local" {
		t.Errorf("image = %v; the change was stored unchecked", got)
	}
}

func TestStaticCallsFromAPluginAreRefusedForNow(t *testing.T) {
	e := installed(t, &asker{answer: func(plugin.ValidateParams) (plugin.ValidateResult, error) {
		return plugin.ValidateResult{Calls: []plugin.StaticCall{{APIVersion: hostAPI, Kind: "Host", Name: "local", Action: "exec"}}}, nil
	}})
	e.write("up1x.yaml", overlayEntry("good"))
	_, err := e.try(apply.WorkspaceRequest{})
	refused(t, err, apply.ReasonInvalidSpec)
}

// validating is an env whose Applier asks a.
func validating(t *testing.T, a *asker) *env {
	t.Helper()
	e := newEnv(t)
	e.applier.Validate = a.validate
	return e
}

func (e *env) stored(kind, name string) bool {
	e.t.Helper()
	obj := e.object(kind, name, `{}`)
	_, err := e.store.Get(e.t.Context(), obj.Key())
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		e.t.Fatal(err)
	}
	return err == nil
}

func TestAnApplyThroughTheAPIIsRefusedWhenAPluginRefusesItsObject(t *testing.T) {
	a := &asker{}
	e := validating(t, a)
	_, err := e.try(apply.Request{FieldManager: "cli", Principal: upik, Objects: []object.Object{e.object("Host", "web", `{"image": "bad"}`)}})
	refused(t, err, apply.ReasonInvalidSpec)
	if e.stored("Host", "web") {
		t.Error("the refused Host was stored")
	}
}

func TestADryRunIsValidatedAndStoresNothing(t *testing.T) {
	a := &asker{}
	e := validating(t, a)
	_, err := e.try(apply.Request{FieldManager: "cli", Principal: upik, DryRun: true, Objects: []object.Object{e.object("Host", "web", `{"image": "bad"}`)}})
	refused(t, err, apply.ReasonInvalidSpec)
	if _, err := e.try(apply.Request{FieldManager: "cli", Principal: upik, DryRun: true, Objects: []object.Object{e.object("Host", "web", `{"image": "ok"}`)}}); err != nil {
		t.Fatal(err)
	}
	if len(a.asked) != 2 || e.stored("Host", "web") {
		t.Errorf("asked %v, stored %v; want two questions and nothing stored", a.asked, e.stored("Host", "web"))
	}
}

func TestAnObjectThatDoesNotChangeIsNotAskedAboutAgain(t *testing.T) {
	a := &asker{}
	e := validating(t, a)
	host := e.object("Host", "web", `{"image": "ok"}`)
	e.apply("cli", upik, host)
	e.apply("cli", upik, host)
	if len(a.asked) != 1 {
		t.Errorf("asked %v, want once", a.asked)
	}
}

func TestAnObjectThatWaitsForOutputsIsNotValidated(t *testing.T) {
	a := &asker{}
	e := validating(t, a)
	e.apply("cli", upik, e.object("Host", "build", `{"image": "dev:1"}`))
	e.apply(root, upik, e.object("Command", "deploy", `{"run": "ssh ${refs['host/build'].status.outputs.addr}"}`))
	if slices.Contains(a.asked, "dev Command/deploy") {
		t.Errorf("asked %v, want no question about the Command that waits for outputs", a.asked)
	}
}

func TestAnObjectThatChangesWhileItsPluginAnswersIsRefused(t *testing.T) {
	t.Run("spec", func(t *testing.T) {
		changedWhileAsked(t, func(e *env) object.Object { return e.object("Host", "web", `{"workdir": "/srv"}`) })
	})
	t.Run("labels", func(t *testing.T) {
		changedWhileAsked(t, func(e *env) object.Object {
			o := e.object("Host", "web", `{}`)
			o.Metadata.Labels = map[string]string{"tier": "web"}
			return o
		})
	})
}

// changedWhileAsked has another client apply the object that change makes
// while the plugin answers, and wants the apply refused as stale.
func changedWhileAsked(t *testing.T, change func(e *env) object.Object) {
	var e *env
	other := func() {
		// Another client changes the object between the question and the
		// store.
		plain := *e.applier
		plain.Validate = nil
		if _, err := plain.Apply(context.Background(), apply.Request{FieldManager: "web", Principal: upik, Surface: principal.CLI, Objects: []object.Object{change(e)}}); err != nil {
			e.t.Error(err)
		}
	}
	a := &asker{}
	a.answer = func(plugin.ValidateParams) (plugin.ValidateResult, error) {
		if len(a.asked) == 1 {
			other()
		}
		return plugin.ValidateResult{}, nil
	}
	e = newEnv(t)
	e.apply("cli", upik, e.object("Host", "web", `{"image": "ok"}`))
	e.applier.Validate = a.validate
	_, err := e.try(apply.Request{FieldManager: "cli", Principal: upik, Objects: []object.Object{e.object("Host", "web", `{"image": "new"}`)}})
	refused(t, err, apply.ReasonValidationStale)
}

func TestAnObjectItsPluginRefusesCanStillBePruned(t *testing.T) {
	answers := map[string]func(plugin.ValidateParams) (plugin.ValidateResult, error){
		"refuses": func(plugin.ValidateParams) (plugin.ValidateResult, error) {
			return plugin.ValidateResult{Problems: []plugin.Problem{{Message: "no longer valid"}}}, nil
		},
		"does not answer": func(plugin.ValidateParams) (plugin.ValidateResult, error) {
			return plugin.ValidateResult{}, context.DeadlineExceeded
		},
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			e := newWorkspace(t, wsFiles(layeredEntry))
			e.trust()
			e.ws.Current = e.apply(apply.WorkspaceRequest{}).Installed
			a := &asker{answer: answer}
			e.ws.Validate = a.validate
			e.write("up1x.yaml", devEntry)
			res := e.apply(apply.WorkspaceRequest{})
			if want := []apply.Prune{{Target: hostRef("web"), Reason: apply.PruneNotDeclared}}; !slices.EqualFunc(res.Prune, want, samePrune) {
				t.Errorf("prune = %+v, want %+v", res.Prune, want)
			}
			if slices.Contains(a.asked, "dev Host/web") {
				t.Errorf("asked %v, want no question about the Host being deleted", a.asked)
			}
		})
	}
}
