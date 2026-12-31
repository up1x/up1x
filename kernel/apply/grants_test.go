package apply_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// newGrantEnv is a server whose plugin runs what it is told, with the Secrets
// prod-key and dev-key, whose label team has the part before the dash. siti is
// an owner, and budi has the Role dev, whose rules are rules. A Db may refer to
// a Secret in its field key, and the Composition Duo renders the App web, whose
// Secret is the one that the output ref of its Db names, Pool the same with a Db
// whose action notify gives ref, and Unit the App web, whose Secret is the one that
// it names itself.
func newGrantEnv(t *testing.T, rules ...string) *lcEnv {
	t.Helper()
	return newGrantEnvWith(t, grantFiles(), rules...)
}

// grantFiles are the files of newGrantEnv.
func grantFiles() map[string]string {
	files := fileSvcFiles()
	files["pkgs/svc/defs/db.yaml"] = strings.Replace(files["pkgs/svc/defs/db.yaml"], "            size: { type: integer }\n",
		"            size: { type: integer }\n            key: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }\n", 1)
	files["pkgs/svc/defs/db.yaml"] += "    - name: notify\n      inputs: { type: object, additionalProperties: true }\n" +
		"      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }\n"
	files["pkgs/svc/defs/pool.yaml"] = composedKind("Pool", "pools", "size: { type: integer }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: {} } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: { token: \"${db.status.outputs.ref}\", "+
			"test: { do: secret, refs: [\"${db.status.outputs.ref}\"] } } } }\n")
	files["pkgs/svc/defs/duo.yaml"] = composedKind("Duo", "duos", "name: { type: string }",
		"    - { id: db, template: { apiVersion: svc.example.com/v1, kind: Db, spec: { test: { do: status, status: { outputs: { ref: { secret: \"${self.spec.name}\", key: value } } } } } } }\n"+
			"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: { token: \"${db.status.outputs.ref}\", "+
			"test: { do: secret, refs: [\"${db.status.outputs.ref}\"] } } } }\n")
	files["pkgs/svc/defs/unit.yaml"] = composedKind("Unit", "units", "name: { type: string }",
		"    - { id: web, template: { apiVersion: svc.example.com/v1, kind: App, spec: { token: { secret: \"${self.spec.name}\", key: value }, "+
			"test: { do: secret, refs: [{ secret: \"${self.spec.name}\", key: value }] } } } }\n")
	return files
}

// newGrantEnvWith is newGrantEnv for the workspace of files.
func newGrantEnvWith(t *testing.T, files map[string]string, rules ...string) *lcEnv {
	t.Helper()
	e, stop := newStoppableEnv(t, files, nil)
	kernel := func(kind, name, spec string) object.Object {
		return object.Object{APIVersion: kinds.APIVersion, Kind: kind, Metadata: object.Meta{Name: name}, Spec: kerneltest.Map(t, spec)}
	}
	objs := []object.Object{
		kernel(kinds.Role, "dev", `{"rules": [`+strings.Join(rules, ",")+`]}`),
		kernel(kinds.RoleBinding, "dev", `{"role": "dev", "subjects": ["user:budi"]}`),
		kernel(kinds.RoleBinding, "owner", `{"role": "owner", "subjects": ["user:siti", "user:upik"]}`),
	}
	for _, team := range []string{"prod", "dev"} {
		s := kernel(kinds.Secret, team+"-key", `{}`)
		s.Metadata.Labels = map[string]string{"team": team}
		objs = append(objs, s)
	}
	e.apply(objs...)
	for _, team := range []string{"prod", "dev"} {
		e.setSecret(team+"-key", "the value of "+team)
	}
	e.applier.Serve = true
	stop()
	e.restart()
	return e
}

// secrets returns the values of the Secrets of the store of e.
func (e *lcEnv) secrets() *secret.Values {
	return secret.New(secret.Options{Store: e.store, Dir: e.store.Workspace(), Keyring: secret.NoKeyring{}})
}

// setSecret writes the value of the Secret named name.
func (e *lcEnv) setSecret(name, val string) {
	e.t.Helper()
	err := e.secrets().Set(e.t.Context(), secret.SetRequest{Secret: object.Key{Name: name}, Value: secret.NewValue([]byte(val)), Principal: upik, Surface: principal.CLI})
	if err != nil {
		e.t.Fatal(err)
	}
}

const (
	applySvc = `{"kinds": ["svc.example.com/Db", "svc.example.com/App", "svc.example.com/Duo", "svc.example.com/Bundle", "up1x.dev/Overlay"], "verbs": ["apply", "run"]}`
	readSvc  = `{"kinds": ["svc.example.com/Db", "svc.example.com/App"], "verbs": ["get"]}`
)

// by applies objs as p through the API.
func (e *lcEnv) by(p principal.Principal, objs ...object.Object) (*apply.Result, error) {
	e.t.Helper()
	return e.try(apply.Request{Objects: objs, FieldManager: "cli", Principal: p})
}

// must is by that has to succeed, and waits for its Runs, which it returns.
func (e *lcEnv) must(p principal.Principal, objs ...object.Object) []run.Created {
	e.t.Helper()
	res, err := e.by(p, objs...)
	if err != nil {
		e.t.Fatalf("apply by %s: %v", p, err)
	}
	var out []run.Created
	for _, name := range res.Runs {
		out = append(out, e.settled(name))
	}
	return out
}

// given returns how often the audit log says that the value of the Secret named
// name was given, and how often it was refused as not granted.
func (e *lcEnv) given(name string) (given, refused int) {
	e.t.Helper()
	var b bytes.Buffer
	if err := e.store.ExportAudit(e.t.Context(), &b, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	for line := range bytes.Lines(b.Bytes()) {
		var a store.AuditEntry
		if err := value.Unmarshal(line, &a); err != nil {
			e.t.Fatal(err)
		}
		switch r := a.SecretResolve; {
		case r == nil || r.Secret != name:
		case r.Refused == "":
			given++
		case r.Refused == run.ReasonSecretNotGranted:
			refused++
		}
	}
	return given, refused
}

// wantRun checks how c ended: Succeeded without a reason, or Failed for it.
func wantRun(t *testing.T, c run.Created, reason string) {
	t.Helper()
	if reason == "" {
		if c.Status.Phase != kinds.PhaseSucceeded {
			t.Fatalf("run = %s %+v, want Succeeded", c.Status.Phase, c.Status.Error)
		}
		return
	}
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != reason {
		t.Fatalf("run = %s %+v, want Failed %s", c.Status.Phase, c.Status.Error, reason)
	}
}

const prodRef = `{"secret": "prod-key", "key": "value"}`

func TestWhoMayNotUseASecretChangesNothingOfAnObjectThatHoldsIt(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t, applySvc, useOwn, readSvc)
	const spec = `"token": ` + prodRef + `, "test": {"do": "secret", "refs": [` + prodRef + `]}`
	app := e.object("App", "a", `{`+spec+`}`)
	for _, c := range e.must(siti, app) {
		wantRun(t, c, "")
	}
	overlay := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "spy"}, Spec: kerneltest.Map(t,
		`{"target": {"kind": "App", "name": "a"}, "patch": {"spec": {"host": "evil"}}}`)}
	for what, obj := range map[string]object.Object{
		"another field":                        e.object("App", "a", `{"host": "evil"}`),
		"an Overlay":                           overlay,
		"a template that reads another object": e.object("App", "a", `{"host": "${refs[\"db/none\"].status.outputs.host}"}`),
	} {
		_, err := e.try(apply.Request{Objects: []object.Object{obj}, FieldManager: "web", Principal: budi})
		forbidden(t, what, err)
	}
	// Who may run it still does, and sending it as it is changes nothing.
	e.must(budi, app)
	wantRun(t, e.settled(e.request(app, "up")), "")
	if given, refused := e.given("prod-key"); given != 2 || refused != 0 {
		t.Errorf("the value was given %d times and refused %d times, want 2 and 0", given, refused)
	}
	// One that holds a Secret that budi may use, or none, is budi's to change.
	e.must(siti, e.object("App", "mine", `{"token": {"secret": "dev-key", "key": "value"}}`), e.object("App", "bare", `{}`))
	for _, name := range []string{"mine", "bare"} {
		if _, err := e.try(apply.Request{Objects: []object.Object{e.object("App", name, `{"host": "h"}`)}, FieldManager: "web", Principal: budi}); err != nil {
			t.Errorf("a change of %s: %v", name, err)
		}
	}
}

func TestASecretThatAnotherObjectNamesIsGivenOnlyWhenWhoeverNamedItMayUseIt(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		secret, reason string
	}{
		"a Secret they may not use": {"prod-key", run.ReasonSecretNotGranted},
		"a Secret they may use":     {"dev-key", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newGrantEnv(t, applySvc, useOwn, readSvc)
			const ref = `{"secret": "${refs[\"db/src\"].status.outputs.name}", "key": "value"}`
			src := e.object("Db", "src", `{"test": {"do": "status", "status": {"outputs": {"name": "`+tt.secret+`"}}}}`)
			e.must(siti, e.object("Db", "src", `{}`), e.object("Db", "other", `{}`))
			app := e.object("App", "a", `{"token": `+ref+`, "db": "db/other", "test": {"do": "secret", "refs": [`+ref+`]}}`)
			e.must(siti, app)
			if rec, _ := e.lookup(app); !render.Waits(rec) {
				t.Fatal("the App renders, want it to wait for the output of src")
			}
			e.must(budi, src)
			last := func() run.Created {
				e.eventually("the App to converge", func() bool {
					cs := e.runs(app, run.LifecycleConverge)
					return len(cs) > 0 && cs[len(cs)-1].Status.Phase.Final() && !cs[len(cs)-1].Unsettled()
				})
				cs := e.runs(app, run.LifecycleConverge)
				return cs[len(cs)-1]
			}
			c := last()
			wantRun(t, c, tt.reason)
			if c.Spec.Principal != budi.String() {
				t.Errorf("origin principal of the converge = %s, want budi", c.Spec.Principal)
			}
			if tt.reason == "" {
				return
			}
			// A change by an owner of something else the App depends on grants
			// nothing that budi was refused.
			e.must(siti, e.object("Db", "other", `{"size": 2}`))
			wantRun(t, e.settled(e.request(app, "up")), tt.reason)
			if given, _ := e.given(tt.secret); given != 0 {
				t.Fatalf("the value was given %d times, want never", given)
			}
			// An owner who sends it as it is does.
			e.must(siti, app)
			wantRun(t, e.settled(e.request(app, "up")), "")
		})
	}
}

func TestASecretGivenToAReferredObjectLaterNeedsTheReferrerAppliedAgain(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t, applySvc, useOwn, readSvc)
	host := e.object("Db", "host", `{}`)
	app := e.object("App", "a", `{"db": "db/host", "test": {"do": "secret", "refs": [`+prodRef+`]}}`)
	e.must(siti, host)
	e.must(siti, app)
	e.must(siti, e.object("Db", "host", `{"key": `+prodRef+`}`))
	wantRun(t, e.settled(e.request(app, "up")), run.ReasonSecretNotGranted)
	// Who may not use it does not grant it, and is not refused either.
	e.must(budi, app)
	wantRun(t, e.settled(e.request(app, "up")), run.ReasonSecretNotGranted)
	if given, _ := e.given("prod-key"); given != 0 {
		t.Fatalf("the value was given %d times, want never", given)
	}
	e.must(siti, app)
	wantRun(t, e.settled(e.request(app, "up")), "")
}

func TestTheSecretsOfACompositionAreGrantedForItsChildren(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t, applySvc, `{"kinds": ["up1x.dev/Secret"], "verbs": ["use"], "when": "object.metadata.name == 'dev-key'"}`)
	for _, name := range []string{"dev-key", "prod-key"} {
		// A Secret that only an output names makes the first converge stale.
		duo := e.object("Duo", "shop", `{"name": "`+name+`"}`)
		e.must(siti, duo)
		for _, c := range e.must(siti, duo) {
			wantRun(t, c, "")
		}
		if given, refused := e.given(name); given != 1 || refused != 0 {
			t.Errorf("the value of %s was given %d times and refused %d times, want 1 and 0", name, given, refused)
		}
	}
	_, err := e.try(apply.Request{Objects: []object.Object{e.object("Duo", "shop", `{"name": "dev-key"}`)}, FieldManager: "cli", Principal: budi})
	forbidden(t, "a change of a Composition whose child holds a Secret", err)
}

func TestASecretThatAnOutputGivesAChildIsJudgedForWhoeverChangedTheOutput(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t, applySvc, `{"kinds": ["svc.example.com/Pool"], "verbs": ["apply"]}`, useOwn, readSvc)
	pool := e.object("Pool", "shop", `{}`)
	// Someone who may not use each Secret writes none that an output chooses, so nobody
	// else gives them one through it.
	_, err := e.by(budi, pool)
	forbidden(t, "a Composition whose child has the Secret that an output names", err)

	e.must(siti, pool)
	db, _ := e.child("Db", "db")
	names := func(p principal.Principal, name string) run.Created {
		t.Helper()
		made, err := e.tryRequestBy(p, db.Object, "notify", map[string]any{"do": "secret", "status": map[string]any{
			"outputs": map[string]any{"ref": map[string]any{"secret": name, "key": "value"}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		e.executor.Submit(made)
		wantRun(t, e.settled(made), "")
		all := e.runs(pool, run.LifecycleConverge)
		return e.settled(all[len(all)-1].Record.Object.Metadata.Name)
	}
	wantRun(t, names(siti, "dev-key"), "")

	// siti wrote the Pool and may use prod-key. budi, who may not, does not have it used.
	if c := names(budi, "prod-key"); c.Status.Phase != kinds.PhaseFailed || c.Spec.Principal != budi.String() {
		t.Errorf("converge = %s for %s, want Failed for budi", c.Status.Phase, c.Spec.Principal)
	}
	web, _ := e.child("App", "web")
	wantRun(t, e.settled(e.request(web.Object, "up")), run.ReasonSecretNotGranted)
	if given, _ := e.given("prod-key"); given != 0 {
		t.Fatalf("the value was given %d times, want never", given)
	}
	e.must(siti, pool)
	wantRun(t, e.settled(e.request(web.Object, "up")), "")
}

func TestAChildKeepsTheSecretItIsStoredWithUntilItsParentConverges(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t)
	unit := func(name string) object.Object { return e.object("Unit", "shop", `{"name": "`+name+`"}`) }
	for _, c := range e.must(siti, unit("prod-key")) {
		wantRun(t, c, "")
	}
	save := func(name string) {
		t.Helper()
		if _, err := e.try(apply.Request{Objects: []object.Object{unit(name)}, FieldManager: "cli", Principal: siti, SaveOnly: true}); err != nil {
			t.Fatal(err)
		}
	}
	save("dev-key")
	web, _ := e.child("App", "web")
	wantRun(t, e.settled(e.request(web.Object, "up")), "")
	granted := func(name string) bool {
		rec, _ := e.lookup(unit(name))
		return rec.Granted[""][name]
	}
	for _, c := range e.must(siti, unit("dev-key")) {
		wantRun(t, c, "")
	}
	// Once the child has the new one, the next apply drops the old.
	e.must(siti, unit("dev-key"))
	if granted("prod-key") || !granted("dev-key") {
		t.Error("the Unit keeps the Secret that no child uses, or has not the one that it does")
	}
	save("prod-key")
	res, err := e.delete(unit("prod-key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range res.Runs {
		wantRun(t, e.settled(name), "")
	}
	if given, refused := e.given("dev-key"); given != 2 || refused != 0 {
		t.Errorf("the value of dev-key was given %d times and refused %d times, want 2 and 0", given, refused)
	}
}

func TestARunKeepsTheSecretsOfItsStartWhenItsObjectIsAppliedAgain(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t)
	file := filepath.Join(t.TempDir(), "go")
	app := func(secret string) object.Object {
		ref := `{"secret": "` + secret + `", "key": "value"}`
		return e.object("App", "a", `{"token": `+ref+`, "test": {"do": "secret", "wait": "`+file+`", "refs": [`+ref+`]}}`)
	}
	res, err := e.by(siti, app("prod-key"))
	if err != nil {
		t.Fatal(err)
	}
	e.eventually("the Run to start", func() bool { _, err := os.Stat(file + ".started"); return err == nil })
	if _, err := e.try(apply.Request{Objects: []object.Object{app("dev-key")}, FieldManager: "cli", Principal: siti, SaveOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wantRun(t, e.settled(res.Runs[0]), "")
}

func TestAnObjectSentWhileItDoesNotRenderIsGrantedItsSecrets(t *testing.T) {
	t.Parallel()
	const ref = `{"secret": "${refs[\"db/src\"].status.outputs.name}", "key": "value"}`
	for name, tt := range map[string]struct {
		token, secret string
		by            principal.Principal
		reason        string
	}{
		"written in it, by an owner":                       {prodRef, "prod-key", siti, ""},
		"written in it, by who may not use it":             {prodRef, "prod-key", budi, run.ReasonSecretNotGranted},
		"given later by who may use it":                    {ref, "dev-key", siti, ""},
		"given later by who may not, though an owner sent": {ref, "prod-key", siti, run.ReasonSecretNotGranted},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newGrantEnv(t, applySvc, useOwn, readSvc)
			e.applier.Serve = false
			src := e.object("Db", "src", `{}`)
			app := e.object("App", "a", `{"host": "${refs[\"db/src\"].status.outputs.host}", "token": `+tt.token+`, "test": {"do": "secret", "refs": [`+tt.token+`]}}`)
			e.apply(src)
			if _, err := e.try(apply.Request{Objects: []object.Object{app}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			e.outputs(src, map[string]any{"name": "dev-key"})
			e.failsToRender(app, "no such key: host")
			// A server opens the store of the local kernel.
			e.applier.Serve = true
			if _, err := e.by(tt.by, app); err != nil {
				t.Fatal(err)
			}
			e.must(budi, e.object("Db", "src", `{"test": {"do": "status", "status": {"outputs": {"host": "h", "name": "`+tt.secret+`"}}}}`))
			e.eventually("the App to converge", func() bool {
				cs := e.runs(app, run.LifecycleConverge)
				return len(cs) > 0 && cs[len(cs)-1].Status.Phase.Final() && !cs[len(cs)-1].Unsettled()
			})
			cs := e.runs(app, run.LifecycleConverge)
			wantRun(t, cs[len(cs)-1], tt.reason)
		})
	}
}

func TestASecretThroughAnObjectThatWaitsStaysGranted(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t, applySvc, useOwn, readSvc)
	src := e.object("Db", "src", givesHost)
	db := e.object("Db", "main", `{"key": `+prodRef+`, "size": "${refs[\"db/src\"].status.outputs.size}"}`)
	app := e.object("App", "web", `{"db": "db/main", "host": "${refs[\"db/other\"].status.outputs.host}", "test": {"do": "secret", "refs": [`+prodRef+`]}}`)
	e.must(siti, src, e.object("Db", "other", givesHost))
	e.outputs(src, map[string]any{"size": 1})
	e.must(siti, db)
	e.must(siti, app)
	wantRun(t, e.settled(e.request(app, "up")), "")
	// The Db waits, and the App renders again meanwhile.
	e.must(siti, e.object("Db", "src", `{"size": 2}`))
	e.outputs(src, nil)
	if rec, _ := e.lookup(db); !render.Waits(rec) {
		t.Fatal("the Db renders, want it to wait")
	}
	e.must(budi, e.object("Db", "other", `{"size": 2, `+givesHost[1:]))
	wantRun(t, e.settled(e.request(app, "up")), "")
	// Whoever comes to refer to it now is granted nothing by that.
	bare := e.object("App", "bare", `{"db": "db/main", "test": {"do": "secret", "refs": [`+prodRef+`]}}`)
	e.must(siti, bare)
	wantRun(t, e.settled(e.request(bare, "up")), run.ReasonSecretNotGranted)
	// The Db renders again by someone who may not use the Secret.
	e.must(budi, e.object("Db", "src", `{"test": {"do": "status", "status": {"outputs": {"size": 3}}}}`))
	if rec, _ := e.lookup(db); render.Waits(rec) {
		t.Fatal("the Db still waits")
	}
	wantRun(t, e.settled(e.request(app, "up")), "")
	wantRun(t, e.settled(e.request(bare, "up")), run.ReasonSecretNotGranted)
}

func TestAFileThatWasGoneForAWhileIsNoNewOne(t *testing.T) {
	t.Parallel()
	for name, page := range map[string]string{"a file": `"page": "page.txt"`, "a folder": `"site": "site"`} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newGrantEnv(t, applySvc, readSvc)
			there, gone := map[string]string{"page.txt": "page", "site/a": "a"}, map[string]string{"page.txt": "", "site": ""}
			e.files(there)
			src := e.object("Db", "src", givesHost)
			e.must(siti, src)
			app := e.object("App", "a", `{`+page+`, "host": "${refs[\"db/src\"].status.outputs.host}"}`)
			e.must(siti, app)
			e.outputs(src, map[string]any{"other": "h"})
			e.files(gone)
			if _, err := e.by(siti, app); err != nil {
				t.Fatal(err)
			}
			e.failsToRender(app, "no such key: host")
			// It is as it was once both are back, whoever sends it.
			e.files(there)
			if _, err := e.by(budi, app); err != nil {
				t.Errorf("apply of what an owner wrote: %v", err)
			}
			_, err := e.by(budi, e.object("App", "a", `{"page": ".env", "host": "h"}`))
			forbidden(t, "another file", err)
			for _, made := range e.outputs(src, map[string]any{"host": "h"}) {
				wantRun(t, e.settled(made), "")
			}
		})
	}
}

func TestOnlyAnOwnerNamesAnotherFileOfTheServer(t *testing.T) {
	t.Parallel()
	e := newGrantEnv(t, applySvc, readSvc)
	e.files(map[string]string{"page.txt": "page", ".env": "TOKEN=s3cr3t", "site/a": "a"})
	overlay := func(target, patch string) object.Object {
		return object.Object{
			APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "spy"},
			Spec: kerneltest.Map(t, `{"target": {"kind": "`+target+`", "name": "held"}, "patch": {"spec": `+patch+`}}`),
		}
	}
	e.must(siti, e.object("App", "held", `{"page": "page.txt"}`), e.object("Bundle", "held", `{"page": "page.txt"}`))
	for what, obj := range map[string]object.Object{
		"a file":                            e.object("App", "new", `{"page": ".env"}`),
		"a file that is not there":          e.object("App", "new", `{"page": "nothing.txt"}`),
		"a folder":                          e.object("App", "held", `{"page": "page.txt", "site": "site"}`),
		"another file":                      e.object("App", "held", `{"page": ".env"}`),
		"through an Overlay":                overlay("App", `{"page": ".env"}`),
		"through a template of its parent":  e.object("Bundle", "held", `{"page": ".env"}`),
		"through an Overlay on a parent":    overlay("Bundle", `{"page": ".env"}`),
		"through a template of its project": e.object("Bundle", "held", `{"page": "${project.name}.txt"}`),
	} {
		for _, dry := range []bool{true, false} {
			_, err := e.try(apply.Request{Objects: []object.Object{obj}, FieldManager: "cli", Principal: budi, Force: true, DryRun: dry, SaveOnly: true})
			forbidden(t, what, err)
			if err != nil && (strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "exist")) {
				t.Errorf("%s: the refusal tells of the file: %v", what, err)
			}
		}
	}
	// What an owner named stays, with what the file holds now, and what names no
	// file is free.
	e.files(map[string]string{"page.txt": "new page"})
	app := e.object("App", "held", `{"host": "h"}`)
	if _, err := e.try(apply.Request{Objects: []object.Object{app}, FieldManager: "web", Principal: budi, SaveOnly: true}); err != nil {
		t.Errorf("a change of another field: %v", err)
	}
	if rec, _ := e.lookup(app); rec.Effective["page"].(map[string]any)["path"] != "page.txt" {
		t.Errorf("effective spec = %v, want its page kept", rec.Effective)
	}
	if _, err := e.try(apply.Request{Objects: []object.Object{e.object("App", "new", `{"page": ".env"}`)}, FieldManager: "cli", Principal: siti, SaveOnly: true}); err != nil {
		t.Errorf("an owner names a file: %v", err)
	}
}

func TestALocalKernelGrantsWhatEveryoneApplies(t *testing.T) {
	t.Parallel()
	e := newLifecycleEnv(t)
	secrets := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "prod-key"}, Spec: map[string]any{}}
	e.apply(secrets)
	values := secret.New(secret.Options{Store: e.store, Dir: e.store.Workspace(), Keyring: secret.NoKeyring{}})
	if err := values.Set(t.Context(), secret.SetRequest{Secret: secrets.Key(), Value: secret.NewValue([]byte("the value")), Principal: upik, Surface: principal.CLI}); err != nil {
		t.Fatal(err)
	}
	app := e.object("App", "a", `{"token": `+prodRef+`, "test": {"do": "secret", "refs": [`+prodRef+`]}}`)
	e.converge(app)
	if rec, _ := e.lookup(app); rec.Granted != nil {
		t.Errorf("granted = %v, want nothing kept on a local kernel", rec.Granted)
	}
}

func TestAnApplyTellsOfOtherObjectsOnlyToWhoMayGetThem(t *testing.T) {
	t.Parallel()
	const readApps = `{"kinds": ["svc.example.com/App", "up1x.dev/Overlay"], "verbs": ["get"]}`
	names := func(res *apply.Result) string {
		var out []string
		for _, ch := range res.Changes {
			out = append(out, ch.Target.Kind+"/"+ch.Target.Name)
		}
		return strings.Join(out, " ")
	}
	for told, rules := range map[bool][]string{false: {applySvc}, true: {applySvc, readApps}} {
		rules = append(rules, `{"kinds": ["svc.example.com/Db"], "verbs": ["delete"]}`)
		e := newGrantEnv(t, rules...)
		labelled := e.object("App", "hidden", `{"db": "db/main"}`)
		overlay := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "hidden-overlay"}, Spec: kerneltest.Map(t,
			`{"target": {"kind": "App", "name": "mine"}, "patch": {"metadata": {"labels": {"tier": "web"}}}}`)}
		e.must(siti, e.object("Db", "main", `{}`), labelled, overlay)

		t.Run("the changes of an apply", func(t *testing.T) {
			spy := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "spy"}, Spec: kerneltest.Map(t,
				`{"target": {"kind": "App", "name": "hidden"}, "patch": {"spec": {"host": "h"}}}`)}
			res, err := e.by(budi, spy)
			if err != nil {
				t.Fatal(err)
			}
			want, visible := "Overlay/spy", 0
			if told {
				want, visible = "Overlay/spy App/hidden", 1
			}
			if got := names(res); got != want || len(res.Runs) != visible || len(res.Runs)+len(res.Hidden) != 1 {
				t.Errorf("told %t: changes %s, Runs %v, hidden %v; want %s, and the Run of the App taken up", told, got, res.Runs, res.Hidden, want)
			}
			e.submit(res.Hidden)
			for _, name := range append(res.Runs, res.Hidden...) {
				e.settled(name)
			}
		})
		t.Run("who still refers to what is deleted", func(t *testing.T) {
			_, err := e.applier.Delete(t.Context(), apply.DeleteRequest{Targets: []render.ObjectRef{{APIVersion: "svc.example.com/v1", Kind: "Db", Name: "main"}}, Principal: budi, Surface: principal.CLI})
			ae := refused(t, err, apply.ReasonObjectInUse)
			refs := ae.Details.(apply.InUseByDetails).Objects[0].Referrers
			if (len(refs) == 1) != told || strings.Contains(ae.Message, "may not read") == told {
				t.Errorf("told %t: %s, referrers %v", told, ae.Message, refs)
			}
		})
		t.Run("an Overlay that does not patch what is applied", func(t *testing.T) {
			mine := e.object("App", "mine", `{}`)
			mine.Metadata.Labels = map[string]string{"tier": "db"}
			_, err := e.by(budi, mine)
			if msg := refused(t, err, apply.ReasonInvalidSpec).Message; strings.Contains(msg, "hidden-overlay") != told {
				t.Errorf("told %t: %s", told, msg)
			}
		})
	}
}

func TestAnApplyNamesTheRunThatIsThereOnlyToWhoMayGetItsObject(t *testing.T) {
	t.Parallel()
	const readAll = `{"kinds": ["svc.example.com/App", "up1x.dev/Overlay"], "verbs": ["get"]}`
	const deleteApps = `{"kinds": ["svc.example.com/App"], "verbs": ["delete"]}`
	for told, rules := range map[bool][]string{false: {applySvc, deleteApps}, true: {applySvc, deleteApps, readAll}} {
		e := newGrantEnv(t, rules...)
		hidden := e.object("App", "hidden", `{}`)
		hidden.Metadata.Labels = map[string]string{"ask": "yes"}
		first, err := e.by(siti, hidden)
		if err != nil {
			t.Fatal(err)
		}
		e.awaiting(first.Runs[0])
		// The Overlay leaves the spec as it is, so the converge that waits is the one that is due.
		spy := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "spy"}, Spec: kerneltest.Map(t,
			`{"target": {"kind": "App", "name": "hidden"}, "patch": {"metadata": {"labels": {"tier": "web"}}}}`)}
		res, err := e.by(budi, spy)
		if err != nil {
			t.Fatal(err)
		}
		shown := fmt.Sprintf("%+v %v", res.Changes, res.Runs)
		for _, ch := range res.Changes {
			shown += fmt.Sprintf(" %+v", ch.Converge)
		}
		if strings.Contains(shown, first.Runs[0]) != told || slices.Contains(res.Runs, first.Runs[0]) != told {
			t.Errorf("told %t: %s", told, shown)
		}
		if slices.Contains(res.Hidden, first.Runs[0]) == told {
			t.Errorf("told %t: hidden %v", told, res.Hidden)
		}

		// Nor by sending it as it is, or by a delete that waits already.
		res, err = e.try(apply.Request{Objects: []object.Object{hidden}, FieldManager: "cli", Principal: budi})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Changes) != 1 || res.Changes[0].Converge == nil || (res.Changes[0].Converge.Name != "") != told || (len(res.Runs) == 1) != told {
			t.Errorf("told %t: the same object again = %+v with the Runs %v", told, res.Changes, res.Runs)
		}
		goes := e.object("App", "goes", `{}`)
		goes.Metadata.Labels = map[string]string{"hold": "yes"}
		e.must(siti, goes)
		del := func(p principal.Principal) *apply.Result {
			t.Helper()
			res, err := e.applier.Delete(t.Context(), apply.DeleteRequest{Targets: []render.ObjectRef{{APIVersion: goes.APIVersion, Kind: goes.Kind, Name: "goes"}}, Principal: p, Surface: principal.CLI})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		waits := del(siti).Runs
		if again := del(siti).Runs; len(waits) != 1 || !slices.Equal(again, waits) {
			t.Errorf("Runs of the delete = %v, and again %v; want the same one", waits, again)
		}
		if res := del(budi); (res.Changes[0].Prune.Name != "") != told || (len(res.Runs) == 1) != told {
			t.Errorf("told %t: the delete again = %+v with the Runs %v", told, res.Changes[0].Prune, res.Runs)
		}
	}
}

func TestARevertTellsWhatTheRevisionHoldsOnlyToWhoMayGetTheObject(t *testing.T) {
	t.Parallel()
	for told, rules := range map[bool][]string{false: {applySvc}, true: {applySvc, readSvc}} {
		e := newGrantEnv(t, rules...)
		bad, good := `{"host": "${refs[\"s3cr3t\"].status.outputs.host}"}`, `{"host": "s3cr3t"}`
		db, app := e.object("Db", "s3cr3t", `{}`), e.object("App", "a", `{}`)
		e.must(siti, db)
		for _, spec := range []string{bad, good, `{"host": "now"}`} {
			if _, err := e.by(siti, e.object("App", "a", spec)); err != nil {
				t.Fatal(err)
			}
		}
		e.goneByDelete(db)
		revert := func(revision int64) (*apply.Result, error) {
			return e.applier.Revert(t.Context(), apply.RevertRequest{Target: app.Key(), Revision: revision, Principal: budi, Surface: principal.CLI, SaveOnly: true})
		}
		res, err := revert(2)
		if err != nil {
			t.Fatal(err)
		}
		if ch := res.Changes[0]; ch.Target.Name != "a" || ch.Op != apply.OpUpdate || (len(ch.Diff) > 0) != told {
			t.Errorf("told %t: change = %+v", told, ch)
		}
		_, err = revert(1)
		if err == nil || strings.Contains(err.Error(), "s3cr3t") != told {
			t.Errorf("told %t: revert to what does not render = %v", told, err)
		}
	}
}

func TestAnApplyOfTheWorkspaceByAnOwnerGrantsEverySecretOfIt(t *testing.T) {
	t.Parallel()
	files := svcFiles()
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: RoleBinding\nmetadata: { name: owners }\nspec: { role: owner, subjects: [\"" + owner.String() + "\"] }\n" +
		"---\napiVersion: up1x.dev/v1alpha1\nkind: Secret\nmetadata: { name: key }\nspec: {}\n" +
		"---\napiVersion: svc.example.com/v1\nkind: App\nmetadata: { name: a }\nspec: { token: { secret: key, key: value }, test: { do: secret, refs: [{ secret: key, key: value }] } }\n"
	e := newWorkspace(t, files)
	e.trust()
	e.apply(apply.WorkspaceRequest{SaveOnly: true})
	app := object.Key{APIVersion: "svc.example.com/v1", Kind: "App", Namespace: object.DefaultNamespace, Name: "a"}
	granted := func() map[string]map[string]bool {
		rec, err := e.store.Get(t.Context(), app)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Granted
	}
	if got := granted(); got != nil {
		t.Fatalf("granted = %v on a local kernel, want nothing", got)
	}
	// The same files on a server, with nothing changed in them.
	e.ws.Serve = true
	for range 2 {
		e.apply(apply.WorkspaceRequest{SaveOnly: true})
		if got := granted(); !got[""]["key"] {
			t.Errorf("granted = %v, want the Secret of the App", got)
		}
	}
}
