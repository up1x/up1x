package render_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/expr"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/overlay"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
)

var now = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

func refOf(obj object.Object) render.ObjectRef {
	return render.ObjectRef{APIVersion: obj.APIVersion, Kind: obj.Kind, Name: obj.Metadata.Name}
}

func TestRefsShowOnlyTheOutputsOfObjects(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	m.put(t, "Database", "db", map[string]any{"host": "db.local", "port": json.Number("5432")})
	r := &render.Renderer{Catalog: cat, Objects: m}

	_, err := renderObject(t, r, newObject(t, cat, "Service", "web", `{"image": "${refs['database/db'].spec.size}"}`))
	wantProblem(t, err, "/spec/image", "undefined field 'spec'")

	_, err = renderObject(t, r, newObject(t, cat, "Service", "web", `{"host": "${refs['database/db'].status.outputs.host + 1}"}`))
	wantProblem(t, err, "/spec/host", "no matching overload")

	res := mustRender(t, r, newObject(t, cat, "Service", "web",
		`{"host": "${refs['database/db'].status.outputs.host}", "port": "${refs['database/db'].status.outputs.port}"}`))
	if res.Spec["host"] != "db.local" || res.Spec["port"] != json.Number("5432") {
		t.Errorf("spec = %v, want the host and port of db", res.Spec)
	}
	want := []render.Reference{{
		Via: render.ViaRefs, Key: "database/db", UID: "uid-db", Digest: "sha256:db",
		Object: render.ObjectRef{APIVersion: "web.example.com/v1", Kind: "Database", Name: "db"},
	}}
	if diff := cmp.Diff(want, res.References); diff != "" {
		t.Errorf("references (-want +got):\n%s", diff)
	}
}

func TestObjectIsNotReadyUntilItsRefsHaveOutputs(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Objects: m}
	obj := newObject(t, cat, "Service", "web", `{"host": "${refs['database/db'].status.outputs.host}"}`)
	// A key with its kind needs no object to be checked.
	p, err := r.Prepare(t.Context(), render.Input{Object: obj, Owners: rootOwned(obj)})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	notReady := func() {
		t.Helper()
		_, err := p.Render(t.Context())
		nr, ok := errors.AsType[*render.NotReadyError](err)
		if !ok {
			t.Fatalf("Render = %v, want a *NotReadyError", err)
		}
		if diff := cmp.Diff([]string{"database/db"}, nr.Refs); diff != "" {
			t.Errorf("refs not ready (-want +got):\n%s", diff)
		}
	}
	notReady()
	m.put(t, "Database", "db", nil)
	notReady()
	m.put(t, "Database", "db", map[string]any{"host": "db.local"})
	res, err := p.Render(t.Context())
	if err != nil || res.Spec["host"] != "db.local" {
		t.Errorf("Render = %v, %v; want the host of db", res, err)
	}
}

func TestRefsKeyWithANameAlone(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	m.put(t, "Database", "toko-web", map[string]any{"host": "db.local"})
	r := &render.Renderer{Catalog: cat, Objects: m}
	// refs.toko-web is refs["toko-web"], not refs.toko minus web.
	short := newObject(t, cat, "Service", "api", `{"host": "${refs.toko-web.status.outputs.host}"}`)
	if res := mustRender(t, r, short); res.Spec["host"] != "db.local" {
		t.Errorf("host = %v, want db.local", res.Spec["host"])
	}
	m.put(t, "Service", "toko-web", map[string]any{"url": "http://toko"})
	_, err := renderObject(t, r, short)
	wantProblem(t, err, "/spec/host", `objects of several kinds are named "toko-web"`)
	mustRender(t, r, newObject(t, cat, "Service", "api", `{"host": "${refs['database/toko-web'].status.outputs.host}"}`))
}

func TestAnExpressionGivesTextToASpecThatTakesText(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	m.put(t, "Database", "db", map[string]any{"host": " DB.local ", "port": json.Number("5432")})
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
	obj := newObject(t, cat, "Service", "web", `{"image": "${refs['database/db'].status.outputs.port}", "port": "${refs['database/db'].status.outputs.port}",
		"host": "${refs['database/db'].status.outputs.host.trim().lowerAscii()}", "env": {"ON": "${1 < 2}", "AT": "${refs['database/db'].status.outputs.port}:80"}}`)
	res := mustRender(t, r, obj)
	want := decodeMap(t, `{"image": "5432", "port": 5432, "host": "db.local", "env": {"ON": "true", "AT": "5432:80"}, "privileged": false}`)
	if diff := cmp.Diff(want, res.Spec); diff != "" {
		t.Errorf("spec (-want +got):\n%s", diff)
	}
	// What is stored of it renders as it is.
	obj.Spec = res.Spec
	p, err := r.Prepare(t.Context(), render.Input{Object: obj, Owners: rootOwned(obj), Stored: &res.Rendered})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := p.Render(t.Context()); err != nil || again.Digest != res.Digest {
		t.Errorf("the stored object renders as %+v, %v, want the digest %s", again, err, res.Digest)
	}

	for spec, msg := range map[string]string{
		`{"image": "${1.5}"}`: "write string(...) around it",
		`{"image": 8080}`:     "got number, want string",
		`{"image": true}`:     "got boolean, want string",
	} {
		_, err := renderObject(t, r, newObject(t, cat, "Service", "web", spec))
		wantProblem(t, err, "/spec/image", msg)
	}
}

func TestDataObjectStatus(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Objects: m}
	upik := newObject(t, cat, "Person", "upik",
		`{"email": "upik@example.com", "organization": "organization/acme", "token": {"secret": "upik-token", "key": "value"}}`)

	res := mustRender(t, r, upik)
	if res.Status == nil {
		t.Fatal("no status for an object of a data kind")
	}
	ready := res.Status.Ready
	if ready.Status != object.ConditionFalse || ready.Reason != render.ReasonRefsNotReady {
		t.Errorf("Ready = %+v, want False with reason RefsNotReady while acme does not exist", ready)
	}
	wantOutputs := map[string]any{"email": "upik@example.com", "organization": "organization/acme"}
	if diff := cmp.Diff(wantOutputs, res.Status.Outputs); diff != "" {
		t.Errorf("outputs, without the sensitive token (-want +got):\n%s", diff)
	}

	m.put(t, "Organization", "acme", nil)
	if res := mustRender(t, r, upik); res.Status.Ready.Status != object.ConditionFalse || !strings.Contains(res.Status.Ready.Message, "upik-token") {
		t.Errorf("Ready = %+v, want False while the Secret upik-token does not exist", res.Status.Ready)
	}
	m.put(t, "Secret", "upik-token", nil)
	if res := mustRender(t, r, upik); res.Status.Ready.Status != object.ConditionTrue {
		t.Errorf("Ready = %+v, want True once acme and upik-token exist", res.Status.Ready)
	}
	if res := mustRender(t, r, newObject(t, cat, "Service", "web", `{"image": "x"}`)); res.Status != nil {
		t.Errorf("an object of a plugin kind got a data status: %+v", res.Status)
	}
}

func TestSensitiveValuesAreReferencesToSecrets(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}

	res := mustRender(t, r, newObject(t, cat, "Service", "web", `{"password": {"secret": "db-pass", "key": "value"}}`))
	want := []render.Reference{{
		Via: render.ViaRef, Path: "/password", Missing: true,
		Object: render.ObjectRef{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Name: "db-pass"},
	}}
	if diff := cmp.Diff(want, res.References); diff != "" {
		t.Errorf("references (-want +got):\n%s", diff)
	}

	for _, kind := range []string{"Service", "Person"} {
		field, spec := "password", `{"password": "hunter2"}`
		if kind == "Person" {
			field, spec = "token", `{"email": "upik@example.com", "token": "hunter2"}`
		}
		_, err := renderObject(t, r, newObject(t, cat, kind, "x", spec))
		re, ok := errors.AsType[*render.Error](err)
		if !ok {
			t.Fatalf("%s: Render = %v, want a *render.Error", kind, err)
		}
		if len(re.Problems) != 1 || re.Problems[0].Pointer != "/spec/"+field {
			t.Errorf("%s: problems = %v, want one at /spec/%s", kind, re.Problems, field)
		}
		wantProblem(t, err, "/spec/"+field, "{secret, key}")
	}
}

func TestNullIsKeptOnlyWhereTheSchemaAllowsIt(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	res := mustRender(t, r, newObject(t, cat, "Service", "web", `{"image": null, "patch": null, "host": "${null}"}`))
	want := map[string]any{"patch": nil, "port": json.Number("80"), "privileged": false}
	if diff := cmp.Diff(want, res.Spec); diff != "" {
		t.Errorf("effective spec (-want +got):\n%s", diff)
	}
}

func TestKindWithoutSpecSchemaHasNoFields(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	for _, spec := range []string{"", `{}`} {
		if res := mustRender(t, r, newObject(t, cat, "Marker", "m", spec)); len(res.Spec) != 0 {
			t.Errorf("spec %q: effective spec = %v, want empty", spec, res.Spec)
		}
	}
	_, err := renderObject(t, r, newObject(t, cat, "Marker", "m", `{"color": "red"}`))
	wantProblem(t, err, "/spec/color", `unknown field "color"`)
}

func TestEffectiveTraitsTimeoutAndLogsFollowTheSpec(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}

	plain := mustRender(t, r, newObject(t, cat, "Service", "web", `{"image": "web:1"}`))
	deploy := plain.Actions["deploy"]
	if deploy.Traits.Privilege != kinds.PrivilegeUser || deploy.TimeoutMs != (5*time.Minute).Milliseconds() || deploy.Logs != kinds.LogsStored {
		t.Errorf("deploy = %+v, want user, the default timeout and stored logs", deploy)
	}

	privileged := mustRender(t, r, newObject(t, cat, "Service", "web", `{"image": "web:1", "privileged": true, "timeout": "30m", "logs": "ephemeral"}`))
	deploy = privileged.Actions["deploy"]
	if deploy.Traits.Privilege != kinds.PrivilegeRoot || deploy.TimeoutMs != (30*time.Minute).Milliseconds() || deploy.Logs != kinds.LogsEphemeral {
		t.Errorf("deploy = %+v, want root, 30m and ephemeral logs from the spec", deploy)
	}
	if plain.Digest == privileged.Digest {
		t.Error("the digest does not change with the spec")
	}

	stored := mustRender(t, r, newObject(t, cat, "Service", "web", `{"logs": "stored"}`))
	restart := stored.Actions["restart"]
	if restart.Logs != kinds.LogsEphemeral {
		t.Errorf("restart logs = %s; the spec never makes ephemeral logs stored", restart.Logs)
	}
	if restart.Traits.Reversibility != kinds.Irreversible {
		t.Errorf("restart reversibility = %s, want irreversible from the root files", restart.Traits.Reversibility)
	}

	_, err := renderObject(t, r, newObject(t, cat, "Service", "web", `{"timeout": "2h"}`))
	wantProblem(t, err, "/spec/timeout", "longer than 1h")
	_, err = renderObject(t, r, newObject(t, cat, "Service", "web", `{"logs": "loud"}`))
	wantProblem(t, err, "/spec/logs", "stored or ephemeral")
}

func TestInputsSchemaFromTheSpec(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}

	res := mustRender(t, r, newObject(t, cat, "Service", "web", `{"inputs": {"properties": {"versi": {"type": "string", "default": "1"}}}}`))
	s := res.Inputs("run")
	if s == nil {
		t.Fatal("no inputs schema for run")
	}
	if diff := cmp.Diff(map[string]any{"versi": "1"}, s.Normalize(map[string]any{}, nil)); diff != "" {
		t.Errorf("default inputs (-want +got):\n%s", diff)
	}
	if err := s.Validate(map[string]any{"tidakada": "1"}); err == nil {
		t.Error("an input the schema does not have is accepted")
	}
	if res.Actions["run"].Inputs == nil {
		t.Error("rendered has no inputs schema for run")
	}
	if res.Inputs("deploy") != nil {
		t.Error("deploy has an inputs schema; its Definition writes none")
	}

	_, err := renderObject(t, r, newObject(t, cat, "Service", "web", `{"inputs": {"type": "nope"}}`))
	wantProblem(t, err, "/spec/inputs", "spec.inputs is not a valid JSON Schema")
}

func TestLabelsAndAnnotationsKeepTheirOrigin(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	declared := newObject(t, cat, "Service", "web", `{"image": "web:1"}`)
	declared.Metadata.Labels = map[string]string{"env": "prod"}
	declared.Metadata.Annotations = map[string]string{"note": "a"}
	owners := rootOwned(declared)

	patched := declared
	patched.Metadata.Labels = map[string]string{"env": "prod", "tier": "front"}
	patched.Metadata.Annotations = map[string]string{"note": "b"}
	in := render.Input{Object: patched, Owners: owners, Overlays: []overlay.Applied{
		{Name: "prod", Origin: overlay.OriginRootFile, Labels: []string{"tier"}, Annotations: []string{"note"}},
	}}
	p, err := r.Prepare(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Render(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantLabels := map[string]render.Entry{
		"env":  {Value: "prod", Origin: render.Origin{FieldManager: render.FieldManagerRootFiles}},
		"tier": {Value: "front", Origin: render.Origin{Overlay: "prod", OverlayOrigin: overlay.OriginRootFile}},
	}
	if diff := cmp.Diff(wantLabels, res.Labels); diff != "" {
		t.Errorf("labels (-want +got):\n%s", diff)
	}
	wantAnnotations := map[string]render.Entry{
		"note": {Value: "b", Origin: render.Origin{Overlay: "prod", OverlayOrigin: overlay.OriginRootFile}},
	}
	if diff := cmp.Diff(wantAnnotations, res.Annotations); diff != "" {
		t.Errorf("annotations (-want +got):\n%s", diff)
	}
	if len(res.APIContribution) != 0 {
		t.Errorf("an object of the root files has a contribution of the API: %v", res.APIContribution)
	}
}

func TestAPIContributionSpreadsThroughReferences(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	r := &render.Renderer{Catalog: cat, Objects: m}
	rendered := func(obj object.Object, owners store.Owners, overlays ...overlay.Applied) *render.Result {
		t.Helper()
		p, err := r.Prepare(t.Context(), render.Input{Object: obj, Owners: owners, Overlays: overlays})
		if err != nil {
			t.Fatal(err)
		}
		res, err := p.Render(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// Keep it, with outputs, for the objects that refer to it.
		obj.Status = map[string]any{"outputs": map[string]any{"url": "http://" + obj.Metadata.Name, "host": "h"}}
		m.objects[refOf(obj)] = render.Target{Object: obj, Digest: res.Digest, Contribution: res.APIContribution}
		return res
	}

	// An agent writes the field env of the Service cache through the API.
	cache := newObject(t, cat, "Service", "cache", `{"image": "redis", "env": {"A": "1"}}`)
	owners := rootOwned(cache)
	owners.Spec["env"] = "mcp"
	envField := render.Contribution{Field: "env", FieldManager: "mcp"}
	if diff := cmp.Diff([]render.Contribution{envField}, rendered(cache, owners).APIContribution); diff != "" {
		t.Errorf("cache (-want +got):\n%s", diff)
	}

	// web reads the outputs of cache, and front those of web: the mark
	// spreads with the chain of objects that caused it.
	web := newObject(t, cat, "Service", "web", `{"host": "${refs['service/cache'].status.outputs.url}"}`)
	viaCache := render.Contribution{Ref: new(refOf(cache)), Via: new(envField)}
	if diff := cmp.Diff([]render.Contribution{viaCache}, rendered(web, rootOwned(web)).APIContribution); diff != "" {
		t.Errorf("web (-want +got):\n%s", diff)
	}
	front := newObject(t, cat, "Service", "front", `{"host": "${refs['service/web'].status.outputs.url}"}`)
	viaWeb := render.Contribution{Ref: new(refOf(web)), Via: new(viaCache)}
	if diff := cmp.Diff([]render.Contribution{viaWeb}, rendered(front, rootOwned(front)).APIContribution); diff != "" {
		t.Errorf("front (-want +got):\n%s", diff)
	}

	// A Database declared through the API marks the Service whose field
	// with x-up1x-ref names it.
	db := newObject(t, cat, "Database", "db", `{"size": 1}`)
	dbOwners := rootOwned(db)
	dbOwners.Object, dbOwners.Spec["size"] = "mcp", "mcp"
	declared := render.Contribution{DeclaredBy: "mcp"}
	want := []render.Contribution{declared, {Field: "size", FieldManager: "mcp"}}
	if diff := cmp.Diff(want, rendered(db, dbOwners).APIContribution); diff != "" {
		t.Errorf("db (-want +got):\n%s", diff)
	}
	api := newObject(t, cat, "Service", "api", `{"db": "database/db"}`)
	want = []render.Contribution{{Ref: new(refOf(db)), Via: new(declared)}}
	if diff := cmp.Diff(want, rendered(api, rootOwned(api)).APIContribution); diff != "" {
		t.Errorf("api (-want +got):\n%s", diff)
	}

	// An Overlay written through the API marks the object it patches.
	plain := newObject(t, cat, "Service", "plain", `{"image": "x"}`)
	patch := overlay.Applied{Name: "agent-patch", Origin: overlay.OriginAPI, Spec: []string{"image"}}
	want = []render.Contribution{{Overlay: "agent-patch"}}
	if diff := cmp.Diff(want, rendered(plain, rootOwned(plain), patch).APIContribution); diff != "" {
		t.Errorf("plain (-want +got):\n%s", diff)
	}
}

func TestAFieldThatAnOverlayAddsIsJudgedByWhereTheOverlayIsWritten(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	web := newObject(t, cat, "Service", "web", `{"image": "web:1"}`)
	patched := newObject(t, cat, "Service", "web", `{"image": "web:1", "env": {"A": "1"}}`)
	adds := func(name string, origin overlay.Origin) overlay.Applied {
		return overlay.Applied{Name: name, Origin: origin, Spec: []string{"env"}}
	}
	written := func(manager string) store.Owners {
		o := rootOwned(web)
		o.Spec["env"] = manager
		return o
	}
	files := adds("files", overlay.OriginRootFile)
	for name, tt := range map[string]struct {
		owners   store.Owners
		overlays []overlay.Applied
		want     []render.Contribution
	}{
		"an Overlay of the files":  {rootOwned(web), []overlay.Applied{files}, nil},
		"an Overlay from the API":  {rootOwned(web), []overlay.Applied{adds("agents", overlay.OriginAPI)}, []render.Contribution{{Overlay: "agents"}}},
		"one of each":              {rootOwned(web), []overlay.Applied{adds("agents", overlay.OriginAPI), files}, []render.Contribution{{Overlay: "agents"}}},
		"over a field of the API":  {written("mcp"), []overlay.Applied{files}, []render.Contribution{{Field: "env", FieldManager: "mcp"}}},
		"over an unknown writer":   {written(""), []overlay.Applied{files}, []render.Contribution{{Field: "env"}}},
		"no Overlay and no writer": {rootOwned(web), nil, []render.Contribution{{Field: "env"}}},
		"an Overlay of another field": {
			rootOwned(web),
			[]overlay.Applied{{Name: "files", Origin: overlay.OriginRootFile, Spec: []string{"image"}}},
			[]render.Contribution{{Field: "env"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, err := r.Prepare(t.Context(), render.Input{Object: patched, Owners: tt.owners, Overlays: tt.overlays})
			if err != nil {
				t.Fatal(err)
			}
			res, err := p.Render(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, res.APIContribution); diff != "" {
				t.Errorf("contribution (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReferenceCyclesAreRejected(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	objs := []object.Object{
		newObject(t, cat, "Service", "a", `{"host": "${refs['service/b'].status.outputs.url}"}`),
		newObject(t, cat, "Service", "b", `{"host": "${refs['service/a'].status.outputs.url}"}`),
		newObject(t, cat, "Service", "c", `{"db": "database/d"}`),
		newObject(t, cat, "Database", "d", `{}`),
	}
	refs := make([]render.ObjectRef, len(objs))
	deps := make([][]render.ObjectRef, len(objs))
	for i, obj := range objs {
		p, err := r.Prepare(t.Context(), render.Input{Object: obj, Owners: rootOwned(obj)})
		if err != nil {
			t.Fatal(err)
		}
		refs[i], deps[i] = refOf(obj), p.DependsOn()
	}
	order, err := render.Order(refs[2:], deps[2:])
	if err != nil || !cmp.Equal(order, []int{1, 0}) {
		t.Errorf("Order(c, d) = %v, %v; want d before c", order, err)
	}
	_, err = render.Order(refs, deps)
	ce, ok := errors.AsType[*render.CycleError](err)
	if !ok {
		t.Fatalf("Order = %v, want a *CycleError", err)
	}
	if diff := cmp.Diff([]render.ObjectRef{refs[0], refs[1], refs[0]}, ce.Cycle); diff != "" {
		t.Errorf("cycle (-want +got):\n%s", diff)
	}
}

func TestKernelObjectsRenderAsDeclared(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	// A kernel kind has no templates: text that looks like one stays text.
	secret := object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "db-pass"},
		Spec: map[string]any{"keys": []any{"value", "${not.a.template}"}},
	}
	res := mustRender(t, r, secret)
	if diff := cmp.Diff(secret.Spec, res.Spec); diff != "" || res.Digest == "" {
		t.Errorf("effective spec (-want +got):\n%s\ndigest %q", diff, res.Digest)
	}
}

func TestRenderedReadsBack(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	m.put(t, "Database", "db", map[string]any{"host": "db.local"})
	r := &render.Renderer{Catalog: cat, Objects: m}
	obj := newObject(t, cat, "Service", "web", `{"host": "${refs['database/db'].status.outputs.host}", "db": "database/db", "privileged": true, "inputs": {"type": "object"}}`)
	obj.Metadata.Labels = map[string]string{"env": "prod"}
	res := mustRender(t, r, obj)
	var rec store.Record
	if err := res.Write(&rec, now); err != nil {
		t.Fatal(err)
	}
	got, ok, err := render.ReadRendered(rec)
	if err != nil || !ok {
		t.Fatalf("ReadRendered = %v, %v", ok, err)
	}
	if diff := cmp.Diff(res.Rendered, got); diff != "" {
		t.Errorf("rendered (-wrote +read):\n%s", diff)
	}
	wantDeps := []object.Key{{APIVersion: "web.example.com/v1", Kind: "Database", Namespace: "default", Name: "db"}}
	if diff := cmp.Diff(wantDeps, rec.DependsOn); diff != "" {
		t.Errorf("depends on (-want +got):\n%s", diff)
	}
	if _, ok, _ := render.ReadRendered(store.Record{}); ok {
		t.Error("a record that was never rendered reads as rendered")
	}
}

// openStore opens a new store in a temporary folder.
func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "store.db"), store.Options{Workspace: "/work/shop"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

var author = &store.Author{Principal: "user:upik", FieldManager: render.FieldManagerRootFiles}

// apply renders in with the objects of the store and writes it with the
// declared spec of declared, creating the object when the store has none
// with its key. It returns the record.
func apply(t *testing.T, s *store.Store, r render.Renderer, in render.Input, declared object.Object) store.Record {
	t.Helper()
	var out store.Record
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		r.Objects = render.StoreObjects(tx, r.Catalog)
		p, err := r.Prepare(t.Context(), in)
		if err != nil {
			return err
		}
		res, err := p.Render(t.Context())
		if err != nil {
			return err
		}
		rec, err := tx.Get(t.Context(), declared.Key())
		switch {
		case errors.Is(err, store.ErrNotFound):
			rec = store.Record{Object: declared}
			if err := res.Write(&rec, now); err != nil {
				return err
			}
			out, err = tx.Create(t.Context(), rec, author)
			return err
		case err != nil:
			return err
		}
		rec.Object.Spec = declared.Spec
		if err := res.Write(&rec, now); err != nil {
			return err
		}
		out, err = tx.Update(t.Context(), rec, author)
		return err
	})
	if err != nil {
		t.Fatalf("apply %s: %v", in.Object.Metadata.Name, err)
	}
	return out
}

func TestChangingADataObjectFindsTheObjectsThatReadIt(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	s := openStore(t)
	r := render.Renderer{Catalog: cat}
	upik := newObject(t, cat, "Person", "upik", `{"email": "upik@example.com", "token": {"secret": "upik-token", "key": "value"}}`)
	web := newObject(t, cat, "Service", "web", `{"host": "${refs['person/upik'].status.outputs.email}"}`)

	token := object.Object{
		APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "upik-token"},
		Spec: map[string]any{"keys": []any{"value"}},
	}
	apply(t, s, r, render.Input{Object: token, Owners: rootOwned(token)}, token)
	rec := apply(t, s, r, render.Input{Object: upik, Owners: rootOwned(upik)}, upik)
	wantStatus := map[string]any{
		"conditions": []any{map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": "2026-12-12T09:00:00Z"}},
		"outputs":    map[string]any{"email": "upik@example.com"},
	}
	if diff := cmp.Diff(wantStatus, rec.Object.Status); diff != "" {
		t.Errorf("status of upik (-want +got):\n%s", diff)
	}
	rec = apply(t, s, r, render.Input{Object: web, Owners: rootOwned(web)}, web)
	if rec.Effective["host"] != "upik@example.com" {
		t.Errorf("host = %v, want the email of upik", rec.Effective["host"])
	}

	upik.Spec["email"] = "upik@example.org"
	apply(t, s, r, render.Input{Object: upik, Owners: rootOwned(upik)}, upik)
	var dependents []string
	err := s.Tx(t.Context(), func(tx *store.Tx) error {
		recs, err := tx.Dependents(t.Context(), upik.Key())
		for _, d := range recs {
			dependents = append(dependents, d.Object.Metadata.Name)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{"web"}, dependents); diff != "" {
		t.Errorf("dependents of upik (-want +got):\n%s", diff)
	}
	rec = apply(t, s, r, render.Input{Object: web, Owners: rootOwned(web)}, web)
	if rec.Effective["host"] != "upik@example.org" || rec.Object.Metadata.Generation != 2 {
		t.Errorf("after the new email: host %v, generation %d; want the new email and generation 2", rec.Effective["host"], rec.Object.Metadata.Generation)
	}
}

func TestOverlayChangesRaiseTheGeneration(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	s := openStore(t)
	r := render.Renderer{Catalog: cat}
	web := newObject(t, cat, "Service", "web", `{"image": "web:1"}`)
	if rec := apply(t, s, r, render.Input{Object: web, Owners: rootOwned(web)}, web); rec.Object.Metadata.Generation != 1 {
		t.Fatalf("generation = %d, want 1", rec.Object.Metadata.Generation)
	}
	patched := newObject(t, cat, "Service", "web", `{"image": "web:2"}`)
	in := render.Input{Object: patched, Owners: rootOwned(web), Overlays: []overlay.Applied{
		{Name: "prod", Origin: overlay.OriginRootFile, Spec: []string{"image"}},
	}}
	rec := apply(t, s, r, in, web)
	if rec.Object.Metadata.Generation != 2 || rec.Effective["image"] != "web:2" {
		t.Errorf("after the Overlay: generation %d, image %v; want 2 and web:2", rec.Object.Metadata.Generation, rec.Effective["image"])
	}
	if rec := apply(t, s, r, in, web); rec.Object.Metadata.Generation != 2 {
		t.Errorf("render again without a change: generation %d, want 2", rec.Object.Metadata.Generation)
	}
}

func TestValuesNotKnownYetCannotBeForged(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	m.put(t, "Organization", "acme", nil)
	r := &render.Renderer{Catalog: cat, Project: render.Project{Name: "shop"}, Objects: m}
	for name, spec := range map[string]string{
		"declared":    `{"email": "upik@example.com", "organization": "organization/acme", "token": {"up1x.dev/unknown": ["hunter2"]}}`,
		"map literal": `{"email": "upik@example.com", "organization": "organization/acme", "token": "${ {'up1x.dev/unknown': ['hunter2']} }"}`,
	} {
		if res, err := renderObject(t, r, newObject(t, cat, "Person", "upik", spec)); err == nil {
			t.Errorf("%s: rendered with token %v, want an error", name, res.Spec["token"])
		}
	}
}

func TestOutputsNotKnownYetAreNotReady(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	m.put(t, "Database", "db", map[string]any{"host": map[string]any{expr.UnknownKey: []any{"x.status.outputs"}}})
	r := &render.Renderer{Catalog: cat, Objects: m}
	_, err := renderObject(t, r, newObject(t, cat, "Service", "web", `{"host": "${refs['database/db'].status.outputs.host}"}`))
	if _, ok := errors.AsType[*render.NotReadyError](err); !ok {
		t.Errorf("Render = %v, want a *NotReadyError while the outputs of db are not known", err)
	}
}

func TestObjectThatIsNotReadyStillShowsWritesThroughTheAPI(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	m := newMemory(cat)
	k, err := cat.Kind("Database")
	if err != nil {
		t.Fatal(err)
	}
	// db exists, was declared through the API, and has no outputs yet.
	db := object.Object{APIVersion: k.APIVersion(), Kind: k.Names.Kind, Metadata: object.Meta{Name: "db", UID: "uid-db"}}
	m.objects[ref(k, "db")] = render.Target{Object: db, Contribution: []render.Contribution{{DeclaredBy: "mcp"}}}
	r := &render.Renderer{Catalog: cat, Objects: m}
	_, err = renderObject(t, r, newObject(t, cat, "Service", "web", `{"host": "${refs['database/db'].status.outputs.host}"}`))
	nr, ok := errors.AsType[*render.NotReadyError](err)
	if !ok {
		t.Fatalf("Render = %v, want a *NotReadyError", err)
	}
	want := []render.Contribution{{Ref: new(ref(k, "db")), Via: &render.Contribution{DeclaredBy: "mcp"}}}
	if diff := cmp.Diff(want, nr.Contribution); diff != "" {
		t.Errorf("contribution (-want +got):\n%s", diff)
	}
}

func TestAFieldMarkedNotATemplateKeepsItsTextAndTheOthersRender(t *testing.T) {
	t.Parallel()
	cat := newCatalog(t, testFiles)
	r := &render.Renderer{Catalog: cat, Objects: newMemory(cat)}
	res := mustRender(t, r, newObject(t, cat, "Service", "web",
		`{"host": "${'sh' + 'op'}", "later": {"text": "${event.data.x}", "literal": "$${kept}"}}`))
	if res.Spec["host"] != "shop" {
		t.Errorf("host = %v, want the template rendered", res.Spec["host"])
	}
	want := map[string]any{"text": "${event.data.x}", "literal": "$${kept}"}
	if diff := cmp.Diff(want, res.Spec["later"]); diff != "" {
		t.Errorf("later (-want +got):\n%s", diff)
	}
	_, err := renderObject(t, r, newObject(t, cat, "Service", "web", `{"host": "${event.data.x}"}`))
	wantProblem(t, err, "/spec/host", "event")
}

func TestReasonTellsAnObjectThatDoesNotRenderFromAnotherError(t *testing.T) {
	for want, err := range map[string]error{
		render.ReasonRefsNotReady: fmt.Errorf("render: %w", &render.NotReadyError{Refs: []string{"db/main"}}),
		render.ReasonRenderFailed: fmt.Errorf("render: %w", &render.Error{}),
		"":                        fmt.Errorf("read the store: %w", context.Canceled),
	} {
		if got := render.Reason(err); got != want {
			t.Errorf("Reason(%v) = %q, want %q", err, got, want)
		}
	}
	if got := render.Reason(nil); got != "" {
		t.Errorf("Reason(nil) = %q, want none", got)
	}
}
