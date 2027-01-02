package apply_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/schema"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
	"github.com/up1x/up1x/spec"
)

const root = render.FieldManagerRootFiles

func TestSameValueAsTheOwnerIsNoConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.apply(root, upik, e.object("Host", "build", `{"workdir": "/src", "env": {"A": "1"}}`))
	e.apply("mcp", agent, e.object("Host", "build", `{"env": {"A": "1"}}`))
	rec := e.get(e.object("Host", "build", ""))
	if got := rec.Owners.Spec["env"]; got != root {
		t.Errorf("owner of env = %q, want %q", got, root)
	}
	if rec.Object.Spec["workdir"] != "/src" {
		t.Errorf("workdir = %v, want /src: another field manager's apply keeps it", rec.Object.Spec["workdir"])
	}
}

func TestOtherValueForAnotherOwnersFieldIsAConflict(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"env": {"A": "1"}}`)
	e.apply(root, upik, host)
	before := e.get(host)
	changed := e.object("Host", "build", `{"env": {"A": "2"}}`)

	_, err := e.try(apply.Request{FieldManager: "mcp", Principal: agent, Objects: []object.Object{changed}})
	ae := refused(t, err, apply.ReasonFieldConflict)
	if ae.Code != -32018 {
		t.Errorf("code = %d, want -32018", ae.Code)
	}
	want := apply.ConflictDetails{Conflicts: []apply.Conflict{{
		Target: render.ObjectRef{APIVersion: host.APIVersion, Kind: "Host", Name: "build"}, Field: "/spec/env", Owner: root,
	}}}
	if diff := cmp.Diff(want, ae.Details); diff != "" {
		t.Errorf("details (-want +got):\n%s", diff)
	}
	if after := e.get(host); after.Object.Metadata.ResourceVersion != before.Object.Metadata.ResourceVersion {
		t.Error("the refused apply changed the store")
	}

	// A user may force, and then owns the field.
	if _, err := e.try(apply.Request{FieldManager: "cli", Principal: upik, Force: true, Objects: []object.Object{changed}}); err != nil {
		t.Fatalf("force by a user: %v", err)
	}
	if rec := e.get(host); rec.Owners.Spec["env"] != "cli" || rec.Effective["env"].(map[string]any)["A"] != "2" {
		t.Errorf("after force: owner %q, env %v; want cli and A=2", rec.Owners.Spec["env"], rec.Effective["env"])
	}
}

func TestAgentNeverForces(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"env": {"A": "1"}}`)
	e.apply(root, upik, host)
	changed := e.object("Host", "build", `{"env": {"A": "2"}}`)
	// An agent through MCP, and an agent marked on the CLI.
	for _, m := range []string{"mcp", "cli"} {
		_, err := e.try(apply.Request{FieldManager: m, Principal: agent, Force: true, Objects: []object.Object{changed}})
		if ae := refused(t, err, apply.ReasonForceByAgent); ae.Code != -32010 {
			t.Errorf("%s: code = %d, want -32010", m, ae.Code)
		}
	}
	if rec := e.get(host); rec.Owners.Spec["env"] != root {
		t.Errorf("owner of env = %q, want %q", rec.Owners.Spec["env"], root)
	}
}

func TestFieldDroppedFromTheFileIsRemovedAndOthersStay(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.apply(root, upik, e.object("Host", "build", `{"image": "dev:1", "workdir": "/src"}`))
	e.apply("mcp", agent, e.object("Host", "build", `{"env": {"A": "1"}}`))
	e.apply(root, upik, e.object("Host", "build", `{"image": "dev:1"}`))
	rec := e.get(e.object("Host", "build", ""))
	if _, ok := rec.Object.Spec["workdir"]; ok {
		t.Error("workdir is still declared after the file dropped it")
	}
	if rec.Object.Spec["env"] == nil || rec.Owners.Spec["env"] != "mcp" {
		t.Errorf("env = %v owned by %q, want the agent's env owned by mcp", rec.Object.Spec["env"], rec.Owners.Spec["env"])
	}
}

func TestKindsThatAnApplyCannotWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	project := object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Project, Metadata: object.Meta{Name: "shop"},
		Spec: map[string]any{"packages": []any{"./pkgs/other"}},
	}
	for _, m := range []string{"mcp", "cli"} {
		_, err := e.try(apply.Request{FieldManager: m, Principal: upik, Objects: []object.Object{project}})
		if ae := refused(t, err, apply.ReasonKindNotApplicable); ae.Code != -32010 {
			t.Errorf("Project from %s: code = %d, want -32010", m, ae.Code)
		}
	}
	if _, err := e.store.Get(t.Context(), project.Key()); err == nil {
		t.Error("a refused Project is in the store")
	}
	for _, kind := range []string{kinds.Definition, kinds.Package, kinds.Plugin, kinds.Run, kinds.Input} {
		obj := object.Object{APIVersion: kinds.APIVersion, Kind: kind, Metadata: object.Meta{Name: "x"}, Spec: map[string]any{}}
		_, err := e.try(apply.Request{FieldManager: root, Principal: upik, Objects: []object.Object{obj}})
		refused(t, err, apply.ReasonKindNotApplicable)
	}
	// An Interface the kernel brings has no objects of its own.
	source := object.Object{APIVersion: "secretsource.up1x.dev/v1", Kind: "SecretSource", Metadata: object.Meta{Name: "x"}, Spec: map[string]any{}}
	_, err := e.try(apply.Request{FieldManager: root, Principal: upik, Objects: []object.Object{source}})
	refused(t, err, apply.ReasonInvalidSpec)
	secret := object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "token"},
		Spec: map[string]any{"keys": []any{"value"}},
	}
	overlay := object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "workdir"},
		Spec: map[string]any{
			"target": map[string]any{"kind": "Host", "name": "build"},
			"patch":  map[string]any{"spec": map[string]any{"workdir": "/srv"}},
		},
	}
	e.apply(root, upik, e.object("Host", "build", `{"image": "dev:1"}`))
	e.apply("mcp", agent, secret, overlay)
	if rec := e.get(e.object("Host", "build", "")); rec.Effective["workdir"] != "/srv" {
		t.Errorf("workdir = %v, want /srv from the Overlay", rec.Effective["workdir"])
	}
}

func TestReservedLabelIsRefusedFromTheFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{}`)
	host.Metadata.Labels = map[string]string{render.LabelParent: "site/shop"}
	_, err := e.try(apply.Request{FieldManager: root, Principal: upik, Objects: []object.Object{host}})
	refused(t, err, apply.ReasonReservedLabel)
	// A Secret of the user does not pass for one that the kernel keeps for an output.
	secret := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "host-build-token"}, Spec: map[string]any{}}
	secret.Metadata.Annotations = map[string]string{run.AnnotationSecretField: "/outputs/token"}
	_, err = e.try(apply.Request{FieldManager: root, Principal: upik, Objects: []object.Object{secret}})
	refused(t, err, apply.ReasonReservedLabel)
	// So is a label with the key of the one annotation that users write.
	host.Metadata.Labels = map[string]string{object.AnnotationOwnership: "observed"}
	_, err = e.try(apply.Request{FieldManager: "mcp", Principal: agent, Objects: []object.Object{host}})
	refused(t, err, apply.ReasonReservedLabel)
}

func TestRevisionRecordsThePrincipalAndTheFieldManager(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.apply(root, upik, e.object("Host", "build", `{"image": "dev:1"}`))
	e.apply("mcp", agent, e.object("Host", "build", `{"env": {"A": "1"}}`))
	host := e.object("Host", "build", "")
	revs, err := e.store.Revisions(t.Context(), host.Key())
	if err != nil {
		t.Fatal(err)
	}
	var got []store.Author
	for _, r := range revs {
		got = append(got, r.Author)
	}
	want := []store.Author{{Principal: "user:upik", FieldManager: root}, {Principal: "agent:upik", FieldManager: "mcp"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("authors (-want +got):\n%s", diff)
	}
}

func TestDryRunStoresNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "dev:1"}`)
	res, err := e.try(apply.Request{FieldManager: root, Principal: upik, DryRun: true, Objects: []object.Object{host}})
	if err != nil {
		t.Fatal(err)
	}
	want := []apply.Change{{
		Target: render.ObjectRef{APIVersion: host.APIVersion, Kind: "Host", Name: "build"}, Op: apply.OpCreate,
		Diff:     []apply.PatchOp{{Op: "add", Path: "/image", Value: "dev:1"}},
		Converge: &apply.RunRef{Action: "deploy", Traits: res.Changes[0].Converge.Traits},
	}}
	if diff := cmp.Diff(want, res.Changes, cmpopts.IgnoreUnexported(apply.RunRef{})); diff != "" {
		t.Errorf("changes (-want +got):\n%s", diff)
	}
	if _, err := e.store.Get(t.Context(), host.Key()); err == nil {
		t.Error("a dry run stored the object")
	}
}

func TestAgentWriteToAHostMarksTheCommandsOnIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	cmd := e.object("Command", "deploy", `{"host": "host/build", "run": "make deploy"}`)
	e.apply(root, upik, e.object("Host", "build", `{"image": "dev:1"}`), cmd)
	before := e.get(cmd)
	if rd, _, _ := render.ReadRendered(before); len(rd.APIContribution) != 0 {
		t.Fatalf("contribution before the agent writes = %v, want none", rd.APIContribution)
	}

	res := e.apply("mcp", agent, e.object("Host", "build", `{"env": {"A": "1"}}`))
	if !slices.ContainsFunc(res.Changes, func(c apply.Change) bool { return c.Target.Kind == "Command" }) {
		t.Errorf("changes %v do not render the Command again", res.Changes)
	}
	after := e.get(cmd)
	rd, _, err := render.ReadRendered(after)
	if err != nil {
		t.Fatal(err)
	}
	hostRef := render.ObjectRef{APIVersion: cmd.APIVersion, Kind: "Host", Name: "build"}
	want := []render.Contribution{{Ref: &hostRef, Via: &render.Contribution{Field: "env", FieldManager: "mcp"}}}
	if diff := cmp.Diff(want, rd.APIContribution); diff != "" {
		t.Errorf("contribution of the Command (-want +got):\n%s", diff)
	}
	if after.Object.Metadata.Generation != before.Object.Metadata.Generation {
		t.Errorf("generation of the Command = %d, want %d: its effective spec did not change", after.Object.Metadata.Generation, before.Object.Metadata.Generation)
	}
}

func TestNotReadyObjectKeepsHowTheAPIShapedIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.apply("mcp", agent, e.object("Host", "build", `{"image": "dev:1"}`))
	cmd := e.object("Command", "deploy", `{"run": "ssh ${refs['host/build'].status.outputs.addr}"}`)
	e.apply(root, upik, cmd)
	rec := e.get(cmd)
	conds, _ := rec.Object.Status["conditions"].([]any)
	if len(conds) != 1 || conds[0].(map[string]any)["reason"] != render.ReasonRefsNotReady {
		t.Errorf("conditions = %v, want Ready=False RefsNotReady", conds)
	}
	rd, ok, err := render.ReadRendered(rec)
	if err != nil || !ok {
		t.Fatalf("ReadRendered = %v, %v", ok, err)
	}
	hostRef := render.ObjectRef{APIVersion: cmd.APIVersion, Kind: "Host", Name: "build"}
	want := []render.Contribution{{Ref: &hostRef, Via: &render.Contribution{DeclaredBy: "mcp"}}}
	if diff := cmp.Diff(want, rd.APIContribution); diff != "" {
		t.Errorf("contribution (-want +got):\n%s", diff)
	}
	if !slices.Contains(rec.DependsOn, hostRef.Key()) {
		t.Errorf("dependsOn = %v, want the Host", rec.DependsOn)
	}
}

func TestApplyWithoutAChangeWritesNothing(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	host := e.object("Host", "build", `{"image": "dev:1"}`)
	e.apply(root, upik, host)
	rv := e.get(host).Object.Metadata.ResourceVersion
	res := e.apply(root, upik, host)
	if res.Changes[0].Op != apply.OpNone || e.get(host).Object.Metadata.ResourceVersion != rv {
		t.Errorf("apply again without a change: op %s; want none and no write", res.Changes[0].Op)
	}
}

func TestDiffMatchesItsSchema(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.apply(root, upik, e.object("Host", "build", `{"image": "dev:1", "env": {"A": "1"}}`), e.object("Command", "deploy", `{"host": "host/build"}`))
	res := e.apply(root, upik, e.object("Host", "build", `{"image": "dev:2", "workdir": "/src"}`), e.object("Command", "deploy", `{"host": "host/build"}`))
	matchesSchema(t, spec.DiffSchema(), res)
	want := []apply.PatchOp{
		{Op: "remove", Path: "/env", Was: map[string]any{"A": "1"}},
		{Op: "replace", Path: "/image", Value: "dev:2", Was: "dev:1"},
		{Op: "add", Path: "/workdir", Value: "/src"},
	}
	if diff := cmp.Diff(want, res.Changes[0].Diff); diff != "" {
		t.Errorf("diff of the Host (-want +got):\n%s", diff)
	}
}

// matchesSchema checks that v, encoded as JSON, is valid against the JSON
// Schema doc.
func matchesSchema(t *testing.T, doc []byte, v any) {
	t.Helper()
	d, err := value.Decode(doc)
	if err != nil {
		t.Fatal(err)
	}
	s, err := schema.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	val, err := value.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(val); err != nil {
		t.Errorf("%s: %v", data, err)
	}
}
