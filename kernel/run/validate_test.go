package run_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

// alarmFiles are a Package whose plugin validates Alarm, Watcher and
// Pinger, but not Note: an Alarm names a Watcher, which names a Pinger,
// and each Watcher and Pinger declares an event.
func alarmFiles() map[string]string {
	def := func(kind, plural, props, events string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".alarms.example.com }\nspec:\n" +
			"  group: alarms.example.com\n  names: { kind: " + kind + ", plural: " + plural + ", singular: " + strings.ToLower(kind) + " }\n" +
			"  owner: { plugin: machines }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec: { type: object, properties: " + props + " }\n" + events
	}
	ref := func(kind string) string {
		return "{ type: string, x-up1x-ref: { kind: alarms.example.com/" + kind + " } }"
	}
	return map[string]string{
		"up1x.yaml":                       "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n",
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\nplugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Alarm, Watcher, Pinger] } }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/machines/bin/plugin":        "#!/bin/sh\n",
		"pkgs/machines/defs/alarm.yaml":   def("Alarm", "alarms", "{ watcher: "+ref("Watcher")+", level: { type: integer } }", ""),
		"pkgs/machines/defs/watcher.yaml": def("Watcher", "watchers", "{ pinger: "+ref("Pinger")+" }", "  events: [{ type: dev.example.watched }]\n"),
		"pkgs/machines/defs/pinger.yaml":  def("Pinger", "pingers", "{}", "  events: [{ type: dev.example.ping, schema: { type: object } }]\n"),
		"pkgs/machines/defs/note.yaml":    def("Note", "notes", "{ text: { type: string } }", ""),
	}
}

// validateEnv runs alarmFiles on the test plugin, which answers
// object/validate as validate says.
func validateEnv(t *testing.T, validate map[string]any) (*execEnv, *apply.Applier) {
	t.Helper()
	e := newExecEnvWith(t, execSetup{files: alarmFiles(), kinds: []string{"Alarm", "Watcher", "Pinger"}, config: map[string]any{"validate": validate}})
	a := &apply.Applier{Store: e.store, Catalog: e.ws.Catalog, Project: render.Project{Name: "shop"}, Policies: e.set, Validate: e.invoker.Validate}
	return e, a
}

func (e *execEnv) applyAll(ctx context.Context, a *apply.Applier, objs ...object.Object) error {
	_, err := a.Apply(ctx, apply.Request{Objects: objs, FieldManager: "cli", Principal: principal.User("budi"), SaveOnly: true})
	return err
}

func (e *execEnv) obj(kind, name, spec string) object.Object {
	o := kerneltest.Object(e.t, e.ws.Catalog, "alarms.example.com/"+kind, name, spec)
	o.Metadata.UID = ""
	return o
}

// stored reports whether the store holds the object of kind named name.
func (e *execEnv) stored(kind, name string) bool {
	e.t.Helper()
	err := e.store.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Get(context.Background(), object.Key{APIVersion: "alarms.example.com/v1", Kind: kind, Name: name})
		return err
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		e.t.Fatal(err)
	}
	return err == nil
}

func TestAnObjectItsPluginRefusesIsNotStored(t *testing.T) {
	e, a := validateEnv(t, map[string]any{"problems": []any{map[string]any{"field": "/spec/level", "message": "too loud"}}})
	err := e.applyAll(t.Context(), a, e.obj("Alarm", "a", `{"level": 9}`))
	ae, ok := errors.AsType[*apply.Error](err)
	if !ok || ae.Reason != apply.ReasonInvalidSpec || !strings.Contains(ae.Message, "/spec/level: too loud") {
		t.Fatalf("apply = %v, want InvalidSpec at /spec/level", err)
	}
	if d, _ := ae.Details.(apply.ValidationDetails); len(d.Problems) != 1 || d.Problems[0].Field != "/spec/level" || d.Target.Name != "a" {
		t.Errorf("details = %+v", ae.Details)
	}
	if e.stored("Alarm", "a") {
		t.Error("the refused Alarm was stored")
	}
	// The question comes outside any Run, so the instance that keeps root
	// never answers it.
	if n := e.routes.roots(); n != 0 {
		t.Errorf("the instance that keeps root was asked for %d times", n)
	}
}

func TestAnObjectIsNotStoredWhenItsPluginDoesNotAnswerInTime(t *testing.T) {
	e, a := validateEnv(t, map[string]any{"stall": true})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := e.applyAll(ctx, a, e.obj("Alarm", "a", `{}`))
	if ae, ok := errors.AsType[*apply.Error](err); !ok || ae.Reason != apply.ReasonValidationFailed {
		t.Fatalf("apply = %v, want ValidationFailed", err)
	}
	if e.stored("Alarm", "a") {
		t.Error("the Alarm was stored unchecked")
	}
}

func TestValidateGetsTheEventsOfTheObjectsNamedDirectlyOnly(t *testing.T) {
	e, a := validateEnv(t, map[string]any{"problems": []any{map[string]any{"field": "", "message": "$refs"}}})
	e.objectOf("alarms.example.com/Pinger", "p", `{}`)
	e.objectOf("alarms.example.com/Watcher", "w", `{"pinger": "pinger/p"}`)
	err := e.applyAll(t.Context(), a, e.obj("Alarm", "a", `{"watcher": "watcher/w"}`))
	if err == nil {
		t.Fatal("apply passed; the plugin answers with the refs it got as a problem")
	}
	msg := err.Error()
	if !strings.Contains(msg, `"path":"/watcher"`) || !strings.Contains(msg, "dev.example.watched") {
		t.Errorf("refs = %s, want the Watcher with its event", msg)
	}
	if strings.Contains(msg, "dev.example.ping") || strings.Contains(msg, `"name":"p"`) {
		t.Errorf("refs = %s, hold the Pinger the Watcher names", msg)
	}
}

func TestAKindItsPluginDoesNotValidateIsStoredWithoutAsking(t *testing.T) {
	e, a := validateEnv(t, map[string]any{"problems": []any{map[string]any{"field": "/spec", "message": "no"}}})
	asked := 0
	validate := a.Validate
	a.Validate = func(ctx context.Context, name string, p plugin.ValidateParams) (plugin.ValidateResult, error) {
		asked++
		return validate(ctx, name, p)
	}
	if err := e.applyAll(t.Context(), a, e.obj("Note", "n", `{"text": "hi"}`)); err != nil {
		t.Fatal(err)
	}
	if asked != 0 || !e.stored("Note", "n") {
		t.Errorf("asked %d times, stored %v", asked, e.stored("Note", "n"))
	}
}

func TestAPluginThatDoesNotKnowValidateLetsTheApplyThrough(t *testing.T) {
	e := newExecEnvWith(t, execSetup{files: alarmFiles(), kinds: []string{"Alarm", "Watcher", "Pinger"}, config: map[string]any{"unknown": []any{"object/validate"}}})
	a := &apply.Applier{Store: e.store, Catalog: e.ws.Catalog, Project: render.Project{Name: "shop"}, Policies: e.set, Validate: e.invoker.Validate}
	if err := e.applyAll(t.Context(), a, e.obj("Alarm", "a", `{}`)); err != nil {
		t.Fatal(err)
	}
	if !e.stored("Alarm", "a") {
		t.Error("the Alarm was not stored")
	}
}
