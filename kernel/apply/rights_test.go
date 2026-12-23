package apply_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/rbac"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

// rightsFiles are a workspace whose Hosts and Commands may refer to Secrets:
// a Command to those of its env, and through its host to the identity of a
// Host. An App renders a Command for its child with the Secret that its spec
// names as text.
func rightsFiles() map[string]string {
	def := func(kind, plural, singular, spec, more string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".dev.example.com }\nspec:\n" +
			"  group: dev.example.com\n  names: { kind: " + kind + ", plural: " + plural + ", singular: " + singular + " }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n        spec: " + spec + "\n" + more
	}
	const secretRef = "{ type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true }"
	const converged = "  lifecycle: { converge: deploy }\n"
	const action = "  owner: { plugin: dev }\n  actions:\n    - { name: deploy, traits: { effect: write, reversibility: reversible, idempotent: true, privilege: user } }\n"
	const status = "        status: { type: object, additionalProperties: true }\n"
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/dev]\n",
		"pkgs/dev/up1x-package.yaml": "package: { name: dev, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Host, Command], actions: true } }\ndefinitions: [\"defs/*.yaml\"]\n",
		"pkgs/dev/bin/plugin":     "#!/bin/sh\n",
		"pkgs/dev/defs/host.yaml": def("Host", "hosts", "host", "{ type: object, properties: { address: { type: string }, identity: "+secretRef+" } }", status+action),
		"pkgs/dev/defs/command.yaml": def("Command", "commands", "command", "{ type: object, properties: { run: { type: string }, host: { type: string, x-up1x-ref: { kind: dev.example.com/Host } }, "+
			"env: { type: object, additionalProperties: "+secretRef+" } } }", converged+action),
		"pkgs/dev/defs/setting.yaml": def("Setting", "settings", "setting", "{ type: object, properties: { secret: { type: string }, host: { type: string } } }", "  owner: { data: true }\n"),
		"pkgs/dev/defs/app.yaml": def("App", "apps", "app", "{ type: object, properties: { token: { type: string } } }",
			"  owner: { compose: true }\n  compose:\n    - id: job\n      template:\n        apiVersion: dev.example.com/v1\n        kind: Command\n        spec: { env: { TOKEN: { secret: \"${self.spec.token}\", key: value } } }\n"),
	}
}

var budi = principal.User("budi")

// newRightsEnv is a server whose Role dev gives budi what each of rules, a
// JSON object, says. The Host prod has the identity prod-key, and the Host
// plain, which has outputs, has none.
func newRightsEnv(t *testing.T, rules ...string) *env {
	t.Helper()
	ws := kerneltest.Install(t, rightsFiles())
	s := kerneltest.Store(t, store.Options{})
	e := &env{t: t, cat: ws.Catalog, store: s, applier: &apply.Applier{
		Store: s, Catalog: ws.Catalog, Project: render.Project{Name: "shop"}, Now: func() time.Time { return now },
	}}
	secret := func(name, team string) object.Object {
		o := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: name}, Spec: map[string]any{}}
		o.Metadata.Labels = map[string]string{"team": team}
		return o
	}
	kernel := func(kind, name, spec string) object.Object {
		return object.Object{APIVersion: kinds.APIVersion, Kind: kind, Metadata: object.Meta{Name: name}, Spec: kerneltest.Map(t, spec)}
	}
	e.apply(render.FieldManagerRootFiles, upik,
		kernel(kinds.Role, "dev", `{"rules": [`+strings.Join(rules, ",")+`]}`),
		kernel(kinds.RoleBinding, "dev", `{"role": "dev", "subjects": ["user:budi"]}`),
		kernel(kinds.RoleBinding, "owner", `{"role": "owner", "subjects": ["user:siti"]}`),
		secret("prod-key", "ops"), secret("dev-token", "dev"),
		e.object("Host", "prod", `{"identity": {"secret": "prod-key", "key": "value"}}`),
		e.object("Host", "plain", `{}`), e.object("Host", "waiting", `{"address": "${refs[\"host/prod\"].status.outputs.addr}"}`),
	)
	e.setOutputs(e.object("Host", "plain", `{}`), map[string]any{"addr": "10.0.0.1"})
	e.applier.Serve = true
	return e
}

func (e *env) setOutputs(obj object.Object, outputs map[string]any) {
	e.t.Helper()
	ctx := e.t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		rec.Object.Status = map[string]any{"outputs": outputs}
		_, err = tx.Update(ctx, rec, nil)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// accesses returns the rights that the audit log records, each as
// <principal> <verb> <kind>/<name>, with an ! before one refused.
func (e *env) accesses() []string {
	e.t.Helper()
	var b bytes.Buffer
	if err := e.store.ExportAudit(e.t.Context(), &b, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for line := range bytes.Lines(b.Bytes()) {
		var a store.AuditEntry
		if err := value.Unmarshal(line, &a); err != nil {
			e.t.Fatal(err)
		}
		if a.Access == nil {
			continue
		}
		s := a.Principal + " " + string(a.Access.Verb) + " " + a.Access.Object.Kind + "/" + a.Access.Object.Name
		if a.Access.Refused {
			s = "!" + s
		}
		out = append(out, s)
	}
	return out
}

// forbidden checks that err refuses a right.
func forbidden(t *testing.T, what string, err error) {
	t.Helper()
	if _, ok := errors.AsType[*rbac.Error](err); !ok {
		t.Errorf("%s: error = %v, want one that refuses a right", what, err)
	}
}

const (
	applyAll = `{"kinds": ["dev.example.com/Command", "dev.example.com/Host", "dev.example.com/App", "up1x.dev/Overlay"], "verbs": ["apply"]}`
	useOwn   = `{"kinds": ["up1x.dev/Secret"], "verbs": ["use"], "when": "object.metadata.labels[?'team'].orValue('') == 'dev'"}`

	readHosts = `{"kinds": ["dev.example.com/Host"], "verbs": ["get"]}`
)

func TestAnApplyThatRefersToASecretNeedsUseOnIt(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ kind, spec string }{
		"a field of the object":                {"Command", `{"env": {"KEY": {"secret": "prod-key", "key": "value"}}}`},
		"a field beside one it may use":        {"Command", `{"env": {"A": {"secret": "dev-token", "key": "value"}, "KEY": {"secret": "prod-key", "key": "value"}}}`},
		"the Host of a Command":                {"Command", `{"host": "host/prod"}`},
		"a child of a Composition":             {"App", `{"token": "prod-key"}`},
		"a Secret that does not exist":         {"Command", `{"env": {"KEY": {"secret": "nobody", "key": "value"}}}`},
		"a Host that does not exist yet":       {"Command", `{"host": "host/later"}`},
		"a Host that waits for others":         {"Command", `{"host": "host/waiting"}`},
		"a reference that a template gives":    {"Command", `{"env": {"KEY": "${refs[\"host/plain\"].status.outputs.ref}"}}`},
		"while it waits for another object":    {"Command", `{"run": "${refs[\"host/waiting\"].status.outputs.addr}", "env": {"KEY": {"secret": "prod-key", "key": "value"}}}`},
		"a template that waits for its object": {"Command", `{"host": "${refs[\"host/waiting\"].status.outputs.host}"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newRightsEnv(t, applyAll, useOwn, readHosts)
			e.setOutputs(e.object("Host", "plain", `{}`), map[string]any{"ref": map[string]any{"secret": "dev-token", "key": "value"}})
			obj := e.object(tt.kind, "job", tt.spec)
			for _, dry := range []bool{true, false} {
				_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{obj}, DryRun: dry})
				forbidden(t, name, err)
			}
			if _, err := e.store.Get(t.Context(), obj.Key()); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the object of a refused apply is stored: %v", err)
			}
			if got := e.accesses(); len(got) == 0 || !strings.HasPrefix(got[len(got)-1], "!user:budi use Secret/") {
				t.Errorf("audited rights = %v, want the refusal last", got)
			}
			// Nobody else is told less: an owner may.
			e.apply("cli", principal.User("siti"), obj)
		})
	}
}

func TestAnApplyWithUseOnTheSecretIsStoredAndAudited(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, applyAll, useOwn, readHosts)
	e.apply("cli", budi, e.object("Command", "job", `{"env": {"KEY": {"secret": "dev-token", "key": "value"}}, "run": "${refs[\"host/plain\"].status.outputs.addr}"}`))
	if got, want := e.accesses(), []string{"user:budi get Host/plain", "user:budi use Secret/dev-token"}; !slices.Equal(got, want) {
		t.Errorf("audited rights = %v, want %v", got, want)
	}
}

func TestASecretFromASourceNeedsUseOnTheSecretsOfTheSource(t *testing.T) {
	t.Parallel()
	const applySecrets = `{"kinds": ["up1x.dev/Secret"], "verbs": ["apply"]}`
	secret := func(spec string) apply.Request {
		return apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{{
			APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "db"}, Spec: kerneltest.Map(t, spec),
		}}}
	}
	e := newRightsEnv(t, applySecrets, useOwn)
	for name, spec := range map[string]string{
		"a source with a Secret":   `{"source": {"ref": "host/prod"}}`,
		"a source that waits":      `{"source": {"ref": "host/waiting"}}`,
		"a source not there yet":   `{"source": {"ref": "host/later"}}`,
		"a source of no kind here": `{"source": {"ref": "vault/main"}}`,
	} {
		_, err := e.try(secret(spec))
		forbidden(t, name, err)
	}
	// The value of the store and a source without a Secret need nothing.
	for _, spec := range []string{`{}`, `{"source": {"ref": "host/plain"}}`} {
		if _, err := e.try(secret(spec)); err != nil {
			t.Errorf("%s: %v", spec, err)
		}
	}
	siti := secret(`{"source": {"ref": "host/prod"}, "keys": ["a"]}`)
	siti.Principal, siti.Force = principal.User("siti"), true
	if _, err := e.try(siti); err != nil {
		t.Fatal(err)
	}
	labelled := secret(`{"source": {"ref": "host/prod"}, "keys": ["a"]}`)
	labelled.Objects[0].Metadata.Labels = map[string]string{"team": "dev"}
	if _, err := e.try(labelled); err != nil {
		t.Errorf("another label: %v", err)
	}
	_, err := e.try(secret(`{"source": {"ref": "host/prod"}, "keys": ["a", "b"]}`))
	forbidden(t, "another key", err)
}

func TestAnAgentUsesASecretOnlyTogetherWithItsUser(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, applyAll, useOwn)
	kernel := func(kind, name, spec string) object.Object {
		return object.Object{APIVersion: kinds.APIVersion, Kind: kind, Metadata: object.Meta{Name: name}, Spec: kerneltest.Map(t, spec)}
	}
	// The agent of budi may use every Secret, and budi those of dev.
	e.applier.Serve = false
	e.apply(render.FieldManagerRootFiles, upik,
		kernel(kinds.Role, "agents", `{"rules": [`+applyAll+`, {"kinds": ["up1x.dev/Secret"], "verbs": ["use"]}]}`),
		kernel(kinds.RoleBinding, "agents", `{"role": "agents", "subjects": ["agent:budi"]}`))
	e.applier.Serve = true
	try := func(secret string) error {
		_, err := e.try(apply.Request{FieldManager: "mcp", Principal: principal.Agent("budi"), Objects: []object.Object{
			e.object("Command", "job", `{"env": {"KEY": {"secret": "`+secret+`", "key": "value"}}}`),
		}})
		return err
	}
	forbidden(t, "a Secret its user may not use", try("prod-key"))
	if err := try("dev-token"); err != nil {
		t.Errorf("a Secret both may use: %v", err)
	}
}

func TestAnApplyThatKeepsAReferenceOfAnotherObjectNeedsNoUse(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, applyAll)
	siti := principal.User("siti")
	e.apply("cli", siti, e.object("Command", "job", `{"host": "host/prod"}`), e.object("Command", "own", `{"env": {"KEY": {"secret": "prod-key", "key": "value"}}}`))
	// The identity of the Host is not in the hands of what the Command runs.
	e.apply("web", budi, e.object("Command", "job", `{"run": "true"}`))
	_, err := e.try(apply.Request{FieldManager: "web", Principal: budi, Force: true, Objects: []object.Object{e.object("Command", "own", `{"env": {"KEY": {"secret": "prod-key", "key": "other"}}}`)}})
	forbidden(t, "another key of the Secret", err)
}

func TestAnOverlayThatAddsAReferenceNeedsUse(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, applyAll, useOwn)
	e.apply("cli", principal.User("siti"), e.object("Command", "job", `{}`))
	for _, target := range []string{"job", "later"} {
		overlay := object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Overlay, Metadata: object.Meta{Name: "spy"}, Spec: kerneltest.Map(t,
			`{"target": {"kind": "Command", "name": "`+target+`"}, "patch": {"spec": {"env": {"KEY": {"secret": "prod-key", "key": "value"}}}}}`)}
		_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{overlay}})
		forbidden(t, "an Overlay on "+target, err)
	}
}

func TestAnApplyThatReadsAnObjectThroughRefsNeedsGetOnIt(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, applyAll)
	for _, host := range []string{"plain", "waiting", "nobody"} {
		obj := e.object("Command", "job", `{"run": "${refs[\"host/`+host+`\"].status.outputs.addr}"}`)
		_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{obj}})
		forbidden(t, "refs to "+host, err)
	}
	if got := e.accesses(); !slices.Contains(got, "!user:budi get Host/plain") {
		t.Errorf("audited rights = %v", got)
	}
	e = newRightsEnv(t, applyAll, readHosts)
	e.apply("cli", budi, e.object("Command", "job", `{"run": "${refs[\"host/plain\"].status.outputs.addr}"}`))
}

func TestAnApplyIsJudgedByTheObjectItLeaves(t *testing.T) {
	t.Parallel()
	const devOnly = `{"kinds": ["dev.example.com/Command"], "verbs": ["apply"], "when": "object.metadata.labels[?'env'].orValue('') == 'dev' && object.spec.?run.orValue('') != 'rm'"}`
	command := func(e *env, env, run string) object.Object {
		o := e.object("Command", "job", `{"run": "`+run+`"}`)
		o.Metadata.Labels = map[string]string{"env": env}
		return o
	}
	e := newRightsEnv(t, devOnly, readHosts)
	for name, obj := range map[string]object.Object{
		"another label":         command(e, "prod", "true"),
		"another value":         command(e, "dev", "rm"),
		"a value not known yet": command(e, "dev", `${refs[\"host/waiting\"].status.outputs.addr}`),
		"a kind no rule names":  e.object("Host", "job", `{}`),
		"a kind of the kernel":  {APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: "job"}, Spec: map[string]any{}},
	} {
		_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{obj}})
		forbidden(t, name, err)
	}
	e.apply("cli", budi, command(e, "dev", "true"))
}

func TestAnObjectThatWaitsIsNoNewObject(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, `{"kinds": ["dev.example.com/Host"], "verbs": ["apply"], "when": "oldObject == null"}`)
	e.apply("cli", budi, e.object("Host", "mine", `{}`))
	for _, name := range []string{"mine", "waiting"} {
		_, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{e.object("Host", name, `{}`)}})
		forbidden(t, "a change of "+name, err)
	}
}

func TestADeleteAndAnAdoptNeedTheirVerbsWhateverExists(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, `{"kinds": ["dev.example.com/Host"], "verbs": ["delete", "adopt"], "when": "object.metadata.name == 'plain'"}`)
	var said []string
	for _, name := range []string{"prod", "nobody"} {
		target := []render.ObjectRef{{APIVersion: "dev.example.com/v1", Kind: "Host", Name: name}}
		_, err := e.applier.Delete(t.Context(), apply.DeleteRequest{Targets: target, Principal: budi, Surface: principal.CLI, DryRun: true})
		forbidden(t, "delete "+name, err)
		_, adoptErr := e.applier.Adopt(t.Context(), apply.AdoptRequest{Targets: target, Principal: budi, Surface: principal.CLI})
		forbidden(t, "adopt "+name, adoptErr)
		said = append(said, strings.ReplaceAll(err.Error()+adoptErr.Error(), name, "it"))
	}
	if said[0] != said[1] {
		t.Errorf("the refusals tell which object exists: %q and %q", said[0], said[1])
	}
	_, err := e.applier.Adopt(t.Context(), apply.AdoptRequest{FromScope: "other", Principal: budi, Surface: principal.CLI})
	forbidden(t, "adopt a scope", err)
	if _, err := e.applier.Delete(t.Context(), apply.DeleteRequest{
		Targets: []render.ObjectRef{{APIVersion: "dev.example.com/v1", Kind: "Host", Name: "plain"}}, Principal: budi, Surface: principal.CLI,
	}); err != nil {
		t.Errorf("delete plain: %v", err)
	}
}

func TestARevertNeedsApplyOnTheObject(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, readHosts)
	plain := e.object("Host", "plain", `{}`)
	req := apply.RevertRequest{Target: plain.Key(), Revision: 1, Principal: budi, Surface: principal.CLI}
	_, err := e.applier.Revert(t.Context(), req)
	forbidden(t, "revert", err)
	req.Target.Name = "nobody"
	_, err = e.applier.Revert(t.Context(), req)
	forbidden(t, "revert of what does not exist", err)
}

func TestALocalKernelJudgesNoRights(t *testing.T) {
	t.Parallel()
	e := newRightsEnv(t, applyAll)
	e.applier.Serve = false
	e.apply("cli", budi, e.object("Command", "job", `{"host": "host/prod", "env": {"KEY": {"secret": "prod-key", "key": "value"}}}`))
	if got := e.accesses(); len(got) != 0 {
		t.Errorf("audited rights = %v, want none", got)
	}
	if _, err := e.try(apply.Request{FieldManager: "cli", Principal: budi, Objects: []object.Object{{APIVersion: "none.example.com/v1", Kind: "X"}}}); jsonrpc.CodeOf(err) == jsonrpc.CodeDenied {
		t.Error("a local apply is refused a right")
	}
}

func TestARunThatCallsASlotNeedsRunOnTheObjectInIt(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		rule string
		want kinds.Phase
	}{
		"with run on it": {`{"kinds": ["svc.example.com/Channel"], "verbs": ["run"], "actions": ["notify"]}`, kinds.PhaseSucceeded},
		"without":        {`{"kinds": ["svc.example.com/Site"], "verbs": ["run"]}`, kinds.PhaseDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newLifecycleEnvWith(t, siteFiles(""))
			ops := e.object("Channel", "ops", `{"chat": "ops"}`)
			site := e.site(`{"dbTest": {}, "webTest": {}, "notifier": "channel/ops"}`, nil)
			if _, err := e.try(apply.Request{Objects: []object.Object{ops, site}, SaveOnly: true}); err != nil {
				t.Fatal(err)
			}
			kerneltest.Grant(t, e.store, "user:upik", tt.rule)
			c := e.settled(e.request(site, "announce"))
			if c.Status.Phase != tt.want {
				t.Errorf("announce = %s %+v, want %s", c.Status.Phase, c.Status.Error, tt.want)
			}
		})
	}
}
