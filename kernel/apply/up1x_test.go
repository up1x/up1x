package apply_test

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/up1x/up1x/kernel/apply"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/store"
)

// up1xIs makes the up1x of e the one of version, with change as for bundledWith.
func (e *wsEnv) up1xIs(version string, change map[string]func(string) string) {
	e.t.Helper()
	e.ws.Build, e.ws.Bundled, e.ws.Owner = version, bundledWith(e.t, version, change), owner.Name
}

// replacing returns the change that replaces old by with, which must be there.
func replacing(t *testing.T, old, with string) func(string) string {
	return func(s string) string {
		if !strings.Contains(s, old) {
			t.Errorf("%q is not in the file", old)
		}
		return strings.Replace(s, old, with, 1)
	}
}

// installedUp1x returns the version that the store records.
func (e *wsEnv) installedUp1x() string {
	e.t.Helper()
	var u store.Up1x
	if err := e.store.Tx(e.t.Context(), func(tx *store.Tx) (err error) {
		u, err = tx.InstalledUp1x(e.t.Context())
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return u.Version
}

const (
	commandAPI = "exec.up1x.dev/v1alpha1"
	helloEntry = "up1x: 1\nproject: { name: shop }\ncommands: { hello: { argv: [echo, hi], workdir: src } }\n"
	workdirDef = "            workdir:\n              type: string\n"
)

func TestAnotherUp1xThatFitsTheWorkspaceGoesOnWithoutAnApply(t *testing.T) {
	t.Parallel()
	e := newWorkspace(t, map[string]string{"up1x.yaml": helloEntry})
	e.up1xIs("0.1.0", nil)
	e.apply(apply.WorkspaceRequest{SaveOnly: true})

	e.up1xIs("0.2.0", map[string]func(string) string{
		"exec/defs/command.yaml": replacing(t, workdirDef, "            umask: { type: string, default: \"022\" }\n"+workdirDef),
	})
	in, err := e.ws.Installed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if v := in.Packages[0].Version.String(); v != "0.2.0" {
		t.Errorf("the Packages of up1x are of %s, want 0.2.0", v)
	}
	if rec, err := e.record(commandAPI, "Command", "hello"); err != nil || rec.Effective["umask"] != "022" {
		t.Errorf("Command hello = %v (%v), want the new default", rec.Effective, err)
	}
	if rec, err := e.record(kinds.APIVersion, kinds.Plugin, "exec"); err != nil || rec.Object.Spec["version"] != "0.2.0" {
		t.Errorf("Plugin exec = %v (%v), want 0.2.0", rec.Object.Spec, err)
	}
	if page, err := e.store.List(t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Run}); err != nil || len(page.Items) != 0 {
		t.Errorf("Runs = %v (%v), want none", page.Items, err)
	}
	if got := e.installedUp1x(); got != "0.2.0" {
		t.Errorf("the store records up1x %s, want 0.2.0", got)
	}
	// A kernel that starts next changes nothing.
	rv, err := e.store.ResourceVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.ws.Installed(t.Context()); err != nil {
		t.Fatal(err)
	}
	if again, err := e.store.ResourceVersion(t.Context()); err != nil || again != rv {
		t.Errorf("the store is at %d (%v), want still %d", again, err, rv)
	}
}

// unfit checks that Installed says that the workspace does not fit the up1x now, with
// want, and that up1x 0.1.0 still loads it.
func (e *wsEnv) unfit(want ...string) {
	e.t.Helper()
	_, err := e.ws.Installed(e.t.Context())
	nie, ok := errors.AsType[*apply.NotInstalledError](err)
	if !ok || nie.Cause == nil {
		e.t.Fatalf("Installed = %v, want why the workspace does not fit", err)
	}
	text := nie.Message + ": " + nie.Cause.Error()
	for _, w := range append(want, "this up1x is 0.2.0", "applied with up1x 0.1.0", "run up1x apply", "install up1x 0.1.0 again") {
		if !strings.Contains(text, w) {
			e.t.Errorf("the message is %q, want it to contain %q", text, w)
		}
	}
	if got := e.installedUp1x(); got != "0.1.0" {
		e.t.Errorf("the store records up1x %s, want still 0.1.0", got)
	}
	e.up1xIs("0.1.0", nil)
	if _, err := e.ws.Installed(e.t.Context()); err != nil {
		e.t.Errorf("Installed of the version before = %v, want it to go on", err)
	}
}

func TestAStoredObjectThatAnotherUp1xRefusesKeepsTheWorkspaceFromLoading(t *testing.T) {
	t.Parallel()
	e := newWorkspace(t, map[string]string{"up1x.yaml": "up1x: 1\nproject: { name: shop }\n"})
	e.up1xIs("0.1.0", nil)
	res := e.apply(apply.WorkspaceRequest{SaveOnly: true})
	// Only the store has it, so no file tells.
	a := &apply.Applier{Store: e.store, Catalog: res.Installed.Catalog, Project: res.Installed.Project, Policies: res.Installed.Policies}
	if _, err := a.Apply(t.Context(), apply.Request{FieldManager: "cli", Principal: owner, Surface: principal.CLI, SaveOnly: true, Objects: []object.Object{{
		APIVersion: commandAPI, Kind: "Command", Metadata: object.Meta{Name: "tidy"}, Spec: map[string]any{"argv": []any{"ls"}, "workdir": "src"},
	}}}); err != nil {
		t.Fatal(err)
	}
	e.up1xIs("0.2.0", map[string]func(string) string{"exec/defs/command.yaml": withoutWorkdir})
	e.unfit("Command/tidy", "workdir")
}

func TestAnObjectThatDidNotRenderBeforeAnotherUp1xKeepsNothingFromLoading(t *testing.T) {
	t.Parallel()
	e := newWorkspace(t, map[string]string{"up1x.yaml": "up1x: 1\nproject: { name: shop }\ncommands:\n" +
		"  tells: { argv: [echo, \"${refs['host/local'].status.outputs.os}\"] }\n  hello: { argv: [echo, hi], workdir: src }\n"})
	e.up1xIs("0.1.0", nil)
	in := e.apply(apply.WorkspaceRequest{SaveOnly: true}).Installed
	// The Host gives what the Command reads, and then no longer.
	for _, outputs := range []map[string]any{{"os": "linux"}, {"arch": "arm64"}} {
		if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
			key := object.Key{APIVersion: commandAPI, Kind: "Host", Namespace: object.DefaultNamespace, Name: "local"}
			rec, err := tx.Get(t.Context(), key)
			if err != nil {
				return err
			}
			if rec.Object.Status == nil {
				rec.Object.Status = map[string]any{}
			}
			rec.Object.Status["outputs"] = outputs
			if _, err := tx.Update(t.Context(), rec, nil); err != nil {
				return err
			}
			s := &apply.Settler{Catalog: in.Catalog, Project: in.Project, Policies: in.Policies}
			_, err = s.OutputsChanged(t.Context(), tx, key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	failed := func() string {
		t.Helper()
		rec, err := e.record(commandAPI, "Command", "tells")
		if err != nil {
			t.Fatal(err)
		}
		msg, _ := rec.Rendered["failed"].(string)
		return msg
	}
	if !strings.Contains(failed(), "os") {
		t.Fatalf("Command tells failed with %q, want it not rendered", failed())
	}
	e.up1xIs("0.2.0", nil)
	if _, err := e.ws.Installed(t.Context()); err != nil {
		t.Errorf("Installed = %v, want the others to go on", err)
	}
	if !strings.Contains(failed(), "os") || e.installedUp1x() != "0.2.0" {
		t.Errorf("Command tells failed with %q, and the store records up1x %s; want it noted still, and 0.2.0", failed(), e.installedUp1x())
	}
	// Another object, which the kinds of the next up1x refuse, still does.
	e.up1xIs("0.3.0", map[string]func(string) string{"exec/defs/command.yaml": withoutWorkdir})
	_, err := e.ws.Installed(t.Context())
	if nie, ok := errors.AsType[*apply.NotInstalledError](err); !ok || nie.Cause == nil || !strings.Contains(nie.Cause.Error(), "hello") {
		t.Errorf("Installed = %v, want Command hello refused", err)
	}
}

func withoutWorkdir(s string) string {
	before, rest, _ := strings.Cut(s, "            workdir:\n")
	_, after, _ := strings.Cut(rest, "            env:\n")
	return before + "            env:\n" + after
}

func TestAKindThatUsesWhatAnotherUp1xLacksKeepsTheWorkspaceFromLoading(t *testing.T) {
	for name, tt := range map[string]struct {
		compose, actions, file, old, with, want string
	}{
		"a field": {
			"{ id: c, template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [ls], workdir: src } } }",
			"{ name: go, steps: [{ name: a, target: compose/c, action: run }] }",
			"exec/defs/command.yaml", workdirDef, "            folder:\n              type: string\n", "workdir",
		},
		"an action": {
			"{ id: c, template: { apiVersion: http.up1x.dev/v1alpha1, kind: HttpApi, spec: { baseURL: \"http://a\" } } }",
			"{ name: go, steps: [{ name: a, target: compose/c, action: head }] }",
			"http/defs/httpapi.yaml", "- name: head\n", "- name: peek\n", "head",
		},
		"an output": {
			"{ id: c, template: { apiVersion: exec.up1x.dev/v1alpha1, kind: Command, spec: { argv: [ls] } } }",
			"{ name: go, steps: [{ name: a, target: compose/c, action: run }], outputs: { code: \"${steps.a.outputs.exitCode}\" } }",
			"exec/defs/command.yaml", "exitCode: { type: integer }", "code: { type: integer }", "exitCode",
		},
	} {
		def := "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: apps.app.example.com }\nspec:\n  group: app.example.com\n  names: { kind: App, plural: apps }\n" +
			"  owner: { compose: true }\n  versions: [{ name: v1, schema: { spec: { type: object } } }]\n  compose:\n    - " + tt.compose + "\n  actions:\n    - " + tt.actions + "\n"
		files := map[string]string{
			"up1x.yaml":                  "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/app]\n",
			"pkgs/app/up1x-package.yaml": "package: { name: app, version: 1.0.0 }\ndefinitions: [\"defs/*.yaml\"]\n",
			"pkgs/app/defs/app.yaml":     def,
		}
		for from, make := range map[string]func(*testing.T) *wsEnv{
			"a local Package":    func(t *testing.T) *wsEnv { return newWorkspace(t, files) },
			"a Package from git": func(t *testing.T) *wsEnv { return newFromGit(t, files).wsEnv },
		} {
			t.Run(name+" in "+from, func(t *testing.T) {
				e := make(t)
				e.up1xIs("0.1.0", nil)
				e.trust()
				e.apply(apply.WorkspaceRequest{SaveOnly: true})
				if _, err := e.ws.Installed(t.Context()); err != nil {
					t.Fatal(err)
				}
				e.up1xIs("0.2.0", map[string]func(string) string{tt.file: replacing(t, tt.old, tt.with)})
				e.unfit("defs/app.yaml:", tt.want)
			})
		}
	}
}

func TestWhatAnotherUp1xMayMoreIsAskedAboutOnAServerAndToldLocally(t *testing.T) {
	t.Parallel()
	more := map[string]func(string) string{"http/up1x-package.yaml": replacing(t, `permissions: ["net:*"`, `permissions: [host-env, "net:*"`)}
	audited := func(e *wsEnv) []string {
		t.Helper()
		var b bytes.Buffer
		if err := e.store.ExportAudit(t.Context(), &b, store.AuditFilter{}); err != nil {
			t.Fatal(err)
		}
		var out []string
		for line := range bytes.Lines(b.Bytes()) {
			var a store.AuditEntry
			if err := json.Unmarshal(line, &a); err != nil {
				t.Fatal(err)
			}
			if a.Trust != nil && a.Trust.Permissions != nil {
				out = append(out, a.Principal+" "+strings.Join(a.Trust.Permissions["http"], ","))
			}
		}
		return out
	}

	local := newWorkspace(t, map[string]string{"up1x.yaml": helloEntry})
	local.up1xIs("0.1.0", nil)
	local.apply(apply.WorkspaceRequest{SaveOnly: true})
	local.up1xIs("0.2.0", more)
	if _, err := local.ws.Installed(t.Context()); err != nil {
		t.Errorf("Installed = %v, want it to go on", err)
	}
	if got := audited(local); !slices.Equal(got, []string{owner.String() + " host-env"}) {
		t.Errorf("the audit log has %q, want the new permission", got)
	}

	server := newWorkspace(t, map[string]string{"up1x.yaml": helloEntry})
	server.ws.Serve = true
	server.up1xIs("0.1.0", nil)
	server.apply(apply.WorkspaceRequest{SaveOnly: true})
	server.up1xIs("0.2.0", more)
	_, err := server.ws.Installed(t.Context())
	nie, ok := errors.AsType[*apply.NotInstalledError](err)
	if !ok || !strings.Contains(nie.Message, "gives the plugin http the permissions host-env") || !strings.Contains(nie.Message, "an owner agrees to that with up1x apply") || strings.Contains(err.Error(), "correct the files") {
		t.Errorf("Installed = %v, want what the owner agrees to", err)
	}
	if got := server.installedUp1x(); got != "0.1.0" {
		t.Errorf("the store records up1x %s, want still 0.1.0", got)
	}
	if _, err := server.try(apply.WorkspaceRequest{SaveOnly: true, Principal: owner.AsAgent()}); reasonOf(err) != apply.ReasonAgentCannotTrust {
		t.Errorf("apply of an agent = %v, want %s", err, apply.ReasonAgentCannotTrust)
	}
	server.apply(apply.WorkspaceRequest{SaveOnly: true})
	if _, err := server.ws.Installed(t.Context()); err != nil {
		t.Errorf("Installed after the apply of the owner = %v", err)
	}
	if got := audited(server); !slices.Equal(got, []string{owner.String() + " host-env"}) {
		t.Errorf("the audit log has %q, want what the owner agreed to", got)
	}
}
