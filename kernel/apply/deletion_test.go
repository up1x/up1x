package apply_test

import (
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/policy"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// requestDeletion creates the Run that deletes obj, judged without
// obligations, moves it to Running when started, and marks obj with it.
// It returns the name of the Run.
func (e *env) requestDeletion(obj object.Object, started bool) string {
	e.t.Helper()
	ctx := e.t.Context()
	var name string
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		r, err := apply.NewRenderer(ctx, tx, e.cat, render.Project{Name: "shop"})
		if err != nil {
			return err
		}
		res, err := r.Render(ctx, rec)
		if err != nil {
			return err
		}
		c, err := run.Create(ctx, tx, run.Request{
			Target: rec, Render: res, Action: "remove",
			Principal: upik, CreatedBy: "user:upik", Surface: principal.CLI, PolicyDigest: "sha256:policies",
		})
		if err != nil {
			return err
		}
		if _, err := run.Judge(ctx, tx, &c, policy.Decision{}, nil, now); err != nil {
			return err
		}
		name = c.Record.Object.Metadata.Name
		if started {
			lease, err := tx.Acquire(ctx, store.ObjectKey(rec.Object.Metadata.UID), "run/"+name, 0)
			if err != nil {
				return err
			}
			if err := run.Begin(ctx, tx, &c, &lease, now); err != nil {
				return err
			}
		}
		rec.Object.Status = map[string]any{"deletionRequested": name}
		_, err = tx.Update(ctx, rec, nil)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return name
}

func (e *env) run(name string) run.Created {
	e.t.Helper()
	var c run.Created
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		c, err = run.Get(e.t.Context(), tx, name)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func TestDeclaringAgainTakesBackADeletionNotStarted(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "dev:1"}`)
	e.apply(root, upik, host)
	name := e.requestDeletion(host, false)

	e.apply(root, upik, host)
	if _, ok := e.get(host).Object.Status["deletionRequested"]; ok {
		t.Error("deletionRequested stays after the object is declared again")
	}
	c := e.run(name)
	if c.Status.Phase != kinds.PhaseStale || c.Status.Error == nil || c.Status.Error.Reason != run.ReasonRedeclared {
		t.Errorf("Run that deletes: phase %s, error %+v; want Stale Redeclared", c.Status.Phase, c.Status.Error)
	}
}

func TestDeclaringAgainWhileTheDeletionRunsIsAConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "dev:1"}`)
	e.apply(root, upik, host)
	name := e.requestDeletion(host, true)
	before := e.get(host)

	again := e.object("Host", "build", `{"image": "dev:2"}`)
	_, err := e.try(apply.Request{FieldManager: root, Principal: upik, Objects: []object.Object{again}})
	ae := refused(t, err, apply.ReasonDeletionInProgress)
	if d, ok := ae.Details.(apply.DeletionDetails); ae.Code != -32018 || !ok || d.Run != name {
		t.Errorf("code %d, details %+v; want -32018 naming Run %s", ae.Code, ae.Details, name)
	}
	if after := e.get(host); after.Object.Metadata.ResourceVersion != before.Object.Metadata.ResourceVersion {
		t.Error("the refused apply changed the object")
	}
	if c := e.run(name); c.Status.Phase != kinds.PhaseRunning {
		t.Errorf("Run that deletes is %s, want Running", c.Status.Phase)
	}
}

func TestADeleteTakesNothingThatTheKernelOrTheFilesWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "dev:1"}`)
	e.apply(root, upik, host)
	waiting := e.requestDeletion(host, false)
	for _, tt := range []struct{ kind, name, reason string }{
		// An agent hides no approval that a person is to give, nor what a program does.
		{kinds.Input, waiting + "-0", apply.ReasonKindNotApplicable},
		{kinds.Run, waiting, apply.ReasonRunNotEnded},
		{kinds.Package, "dev", apply.ReasonKindNotApplicable},
		{kinds.Definition, "hosts.dev.example.com", apply.ReasonKindNotApplicable},
		{kinds.Plugin, "dev", apply.ReasonKindNotApplicable},
		{kinds.Project, "shop", apply.ReasonKindNotApplicable},
		{kinds.Policy, "ask", apply.ReasonKindNotApplicable},
		{kinds.Role, "owner", apply.ReasonKindNotApplicable},
		{kinds.RoleBinding, "owners", apply.ReasonKindNotApplicable},
	} {
		for _, p := range []principal.Principal{agent, upik} {
			_, err := e.applier.Delete(t.Context(), apply.DeleteRequest{
				Targets: []render.ObjectRef{{APIVersion: kinds.APIVersion, Kind: tt.kind, Name: tt.name}}, Principal: p, Surface: principal.MCP,
			})
			refused(t, err, tt.reason)
		}
	}
	if c := e.run(waiting); c.Status.Phase.Final() {
		t.Errorf("the Run is %s after the refused deletes", c.Status.Phase)
	}
}
