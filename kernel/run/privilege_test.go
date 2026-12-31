package run_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/jsonrpc"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/plugin"
	"github.com/up1x/up1x/kernel/principal"
	"github.com/up1x/up1x/kernel/render"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/secret"
	"github.com/up1x/up1x/kernel/store"
)

// rootDefinitions are a Box, whose action sudo needs root and raises its
// privileges on the Box itself, as its become.password is marked
// x-up1x-privilege-secret; a Job, whose host names the Box where its root
// action raises them; and a Tool, which names no place, so its root action
// raises them on this machine. Each kind has a user action peek too, and
// a root action rehearse that has a dry run.
func rootFiles(policies string) map[string]string {
	actions := `
  actions:
    - name: sudo
      inputs: { type: object, additionalProperties: true, properties: { secret: { type: string, x-up1x-sensitive: true } } }
      traits: { effect: write, reversibility: reversible, idempotent: true, privilege: root, runsPrograms: false }
    - name: peek
      inputs: { type: object, additionalProperties: true, properties: { secret: { type: string, x-up1x-sensitive: true } } }
      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }
    - name: rehearse
      inputs: { type: object, additionalProperties: true }
      traits: { effect: write, reversibility: reversible, idempotent: true, dryRun: true, privilege: root, runsPrograms: false }
`
	def := func(kind, plural, props string) string {
		return "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: " + plural + ".boxes.example.com }\nspec:\n" +
			"  group: boxes.example.com\n  names: { kind: " + kind + ", plural: " + plural + ", singular: " + strings.ToLower(kind) + " }\n" +
			"  owner: { plugin: machines }\n" +
			"  versions:\n    - name: v1\n      served: true\n      storage: true\n" +
			"      schema:\n        spec:\n          type: object\n          properties:\n" + props + "        status: { type: object }\n" + actions
	}
	return map[string]string{
		"up1x.yaml": "up1x: 1\nproject: { name: shop }\npackages: [./pkgs/machines]\n" + policies,
		"pkgs/machines/up1x-package.yaml": "package: { name: machines, version: 1.0.0 }\n" +
			"plugin: { type: exec, entry: bin/plugin, protocol: \"1\", roles: { kinds: [Box, Job, Tool], actions: true }, permissions: [privileged] }\n" +
			"definitions: [\"defs/*.yaml\"]\n",
		"pkgs/machines/bin/plugin": "#!/bin/sh\n",
		"pkgs/machines/defs/box.yaml": def("Box", "boxes",
			"            address: { type: string }\n            identity: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }\n"+
				"            become:\n              type: object\n              properties:\n"+
				"                password: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-privilege-secret: true }\n"+
				"                nopasswd: { type: boolean, x-up1x-privilege-nopasswd: true }\n"),
		"pkgs/machines/defs/job.yaml": def("Job", "jobs",
			"            host: { type: string, x-up1x-ref: { kind: boxes.example.com/Box }, x-up1x-privilege-scope: true }\n"+
				"            other: { type: string, x-up1x-ref: { kind: boxes.example.com/Box } }\n"),
		"pkgs/machines/defs/tool.yaml": def("Tool", "tools", "            note: { type: string }\n"),
	}
}

// rootEnv runs the kinds of rootFiles with the kernel's passwords.
type rootEnv struct {
	*execEnv
	settings run.PrivilegeSettings
}

func newRootEnv(t *testing.T, policies string) *rootEnv {
	t.Helper()
	return newRootEnvWith(t, policies, execSetup{})
}

// newRootEnvWith is newRootEnv with the config, cancelGrace and serve of o.
func newRootEnvWith(t *testing.T, policies string, o execSetup) *rootEnv {
	t.Helper()
	r := &rootEnv{settings: run.PrivilegeSettings{Project: "shop", Owner: "budi", Cache: kinds.DefaultPrivilegeCache}}
	r.execEnv = newExecEnvWith(t, execSetup{
		files: rootFiles(policies), kinds: []string{"Box", "Job", "Tool"}, actions: []string{"sudo", "peek", "rehearse"},
		privilege: func() run.PrivilegeSettings { return r.settings },
		config:    o.config, cancelGrace: o.cancelGrace, serve: o.serve,
	})
	r.start()
	return r
}

// object stores an object of kind with spec, written as JSON or YAML.
func (e *rootEnv) object(kind, name, spec string) store.Record {
	e.t.Helper()
	return e.put("boxes.example.com/"+kind, name, spec)
}

// sudo submits the root action on rec, which expects the password want.
func (e *rootEnv) sudo(rec store.Record, want string, o runOptions) string {
	e.t.Helper()
	if o.inputs == nil {
		o.inputs = map[string]any{}
	}
	o.inputs["do"] = "sudo"
	if want != "" {
		o.inputs["expect"] = want
	}
	return e.submit(rec, "sudo", o)
}

// inputs returns the Inputs of the Run named name, in the order of their
// names.
func (e *rootEnv) inputs(name string) []run.Input {
	e.t.Helper()
	var out []run.Input
	for i := range 10 {
		in, ok := e.inputAt(name, i)
		if ok {
			out = append(out, in)
		}
	}
	return out
}

func (e *rootEnv) inputAt(name string, i int) (run.Input, bool) {
	var in run.Input
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		in, err = run.GetInput(e.t.Context(), tx, name+"-"+itoa(i))
		return err
	})
	return in, err == nil
}

func itoa(i int) string { return string(rune('0' + i)) }

// pending returns the Pending Input of the Run named name that asks for a
// password, failing the test when there is none.
func (e *rootEnv) passwordInput(name string) run.Input {
	e.t.Helper()
	for _, in := range e.inputs(name) {
		if in.Spec.Purpose == kinds.PurposePrivilege && in.Status.Phase == kinds.InputPending {
			return in
		}
	}
	e.t.Fatalf("run %s asks for no password; its Inputs are %+v", name, e.inputs(name))
	return run.Input{}
}

func (e *rootEnv) hasPasswordInput(name string) bool {
	for _, in := range e.inputs(name) {
		if in.Spec.Purpose == kinds.PurposePrivilege {
			return true
		}
	}
	return false
}

// answer answers the Input in, as by from the CLI.
func (e *rootEnv) answer(in run.Input, by principal.Principal, value string) error {
	return e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		_, err := run.Answer(e.t.Context(), tx, run.AnswerRequest{
			Input: in.Record.Object.Metadata.Name, By: by, Surface: principal.CLI, Value: value,
			Owner: "budi", Passwords: e.invoker.Passwords(), Now: time.Now(),
		})
		return err
	})
}

// approveAll approves every Pending approval of the Run named name.
func (e *rootEnv) approveAll(name string) {
	e.t.Helper()
	for _, in := range e.inputs(name) {
		if in.Spec.Type == kinds.InputApproval && in.Status.Phase == kinds.InputPending {
			if err := e.answer(in, principal.User("budi"), kinds.AnswerApprove); err != nil {
				e.t.Fatal(err)
			}
		}
	}
	e.executor.Submit(name)
}

// give approves the Run named name and types the password pw.
func (e *rootEnv) give(name, pw string) {
	e.t.Helper()
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	e.approveAll(name)
	if err := e.answer(e.passwordInput(name), principal.User("budi"), pw); err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(name)
}

// wantAsked waits for the Run named name to end Succeeded, and checks
// whether its plugin asked for a password.
func (e *rootEnv) wantSucceeded(name string, asked bool) run.Created {
	e.t.Helper()
	c := e.awaitFinal(name)
	if c.Status.Phase != kinds.PhaseSucceeded {
		e.t.Fatalf("run %s is %s, want Succeeded (error %+v)", name, c.Status.Phase, c.Status.Error)
	}
	if got := c.Status.Outputs["asked"]; got != asked {
		e.t.Errorf("run %s: asked = %v, want %v", name, got, asked)
	}
	return c
}

func (e *rootEnv) awaitFinal(name string) run.Created {
	e.t.Helper()
	return e.await(name, "final", func(s run.State) bool { return s.Phase.Final() })
}

const box = `{"address": "10.0.0.1"}`

func TestARootRunGetsThePasswordAfterOneInputAndTheNextUsesTheCache(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	first := e.sudo(b, "hunter2", runOptions{})
	e.awaitPhase(first, kinds.PhaseAwaitingInput)
	ins := e.inputs(first)
	// The approval and the password are asked together: the approval
	// first, the password last.
	if len(ins) != 2 || ins[0].Spec.Type != kinds.InputApproval || ins[1].Spec.Purpose != kinds.PurposePrivilege || ins[1].Spec.Type != kinds.InputSecret {
		t.Fatalf("inputs = %+v, want an approval and then a password", ins)
	}
	if !strings.Contains(ins[1].Spec.Prompt, "box/server") {
		t.Errorf("prompt = %q, want it to name the place", ins[1].Spec.Prompt)
	}
	e.give(first, "hunter2")
	c := e.wantSucceeded(first, true)
	if p, _ := c.Status.Outputs["privilege"].(map[string]any); p["password"] != true {
		t.Errorf("privilege = %v, want password true", c.Status.Outputs["privilege"])
	}
	// The Input does not keep the password.
	for _, in := range e.inputs(first) {
		for _, a := range in.Status.Answers {
			if a.Value == "hunter2" {
				t.Errorf("input %s keeps the password", in.Record.Object.Metadata.Name)
			}
		}
	}

	second := e.sudo(b, "hunter2", runOptions{})
	e.awaitPhase(second, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(second) {
		t.Fatal("the second Run asks for the password, want the cache")
	}
	e.approveAll(second)
	e.wantSucceeded(second, true)
}

func TestThePasswordIsNeverStoredLoggedOrAudited(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	// The plugin takes any password, so that the Run holds none in its
	// inputs.
	name := e.sudo(b, "", runOptions{})
	e.give(name, "pw-zq81-never-stored")
	e.wantSucceeded(name, true)
	if bytes.Contains(e.storeBytes(), []byte("pw-zq81-never-stored")) {
		t.Error("the store holds the password")
	}
	var audit strings.Builder
	if err := e.store.ExportAudit(t.Context(), &audit, store.AuditFilter{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(audit.String(), "pw-zq81-never-stored") {
		t.Error("the audit log holds the password")
	}
	if !strings.Contains(audit.String(), `"privilege":"input"`) {
		t.Errorf("the audit log does not record where the password came from:\n%s", audit.String())
	}
	logs := e.logText(name)
	if strings.Contains(logs, "pw-zq81-never-stored") || !strings.Contains(logs, secret.Marker) {
		t.Errorf("log = %q, want the password masked", logs)
	}
}

func TestChangingTheAddressOfAnObjectAsksForANewPassword(t *testing.T) {
	e := newRootEnv(t, "")
	a := e.object("Box", "server", box)
	twin := e.object("Box", "twin", box)
	first := e.sudo(a, "pw", runOptions{})
	e.give(first, "pw")
	e.wantSucceeded(first, true)

	// Another Box is another place: it asks.
	other := e.sudo(twin, "pw", runOptions{})
	e.awaitPhase(other, kinds.PhaseAwaitingInput)
	if !e.hasPasswordInput(other) {
		t.Error("a Run on another Box uses the cache")
	}
	e.executor.Cancel(t.Context(), other) //nolint:errcheck // only clears the way

	// The same Box, unchanged, uses the cache.
	same := e.sudo(a, "pw", runOptions{})
	e.awaitPhase(same, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(same) {
		t.Error("a Run on the same Box asks again")
	}
	e.approveAll(same)
	e.wantSucceeded(same, true)

	// The same Box, its UID kept, at another address: a new password.
	e.respec("boxes.example.com/Box", "server", `{"address": "10.0.0.2"}`)
	moved := e.sudo(a, "pw", runOptions{})
	e.awaitPhase(moved, kinds.PhaseAwaitingInput)
	if !e.hasPasswordInput(moved) {
		t.Error("a Run on the Box at another address uses the cache")
	}
}

func TestAJobRaisesItsPrivilegesOnTheBoxItsHostNames(t *testing.T) {
	e := newRootEnv(t, "")
	e.object("Box", "server", box)
	j := e.object("Job", "backup", `{"host": "box/server"}`)
	first := e.sudo(j, "pw", runOptions{})
	e.awaitPhase(first, kinds.PhaseAwaitingInput)
	if in := e.passwordInput(first); !strings.Contains(in.Spec.Prompt, "box/server") {
		t.Errorf("prompt = %q, want the Box the host names", in.Spec.Prompt)
	}
	e.give(first, "pw")
	e.wantSucceeded(first, true)
	// A Run on the Box itself shares the place, and so the cache.
	onBox := e.sudo(e.object("Box", "server2", box), "pw", runOptions{})
	e.awaitPhase(onBox, kinds.PhaseAwaitingInput)
	if !e.hasPasswordInput(onBox) {
		t.Error("another Box uses the cache of box/server")
	}
}

func TestTheBecomePasswordOfThePlaceIsResolvedWithoutAnInput(t *testing.T) {
	e := newRootEnv(t, "")
	e.secret("server-sudo", "from-the-secret")
	b := e.object("Box", "server", `{"address": "10.0.0.1", "become": {"password": {"secret": "server-sudo", "key": "value"}}}`)
	name := e.sudo(b, "from-the-secret", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(name) {
		t.Fatal("a Box with become.password asks for a password")
	}
	e.approveAll(name)
	e.wantSucceeded(name, true)
}

func TestTheBecomePasswordIsGivenOnAServerOnlyWhereItIsGranted(t *testing.T) {
	const boxRef = "boxes.example.com/v1/Box/server"
	for name, tt := range map[string]struct {
		kind    string
		granted map[string]map[string]bool
		reason  string
	}{
		"on the Box, granted":                   {"Box", map[string]map[string]bool{"": {"box-sudo": true}}, ""},
		"on the Box, applied by nobody":         {"Box", nil, run.ReasonSecretNotGranted},
		"on the Box, refused":                   {"Box", map[string]map[string]bool{"": {"box-sudo": false}}, run.ReasonSecretNotGranted},
		"on a Job, granted through its Box":     {"Job", map[string]map[string]bool{boxRef: {"box-sudo": true}}, ""},
		"on a Job, granted for the Job alone":   {"Job", map[string]map[string]bool{"": {"box-sudo": true}}, run.ReasonSecretNotGranted},
		"on a Job, granted through another Box": {"Job", map[string]map[string]bool{boxRef + "2": {"box-sudo": true}}, run.ReasonSecretNotGranted},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRootEnvWith(t, "", execSetup{serve: true})
			e.secret("box-sudo", "of-the-box")
			target := e.object("Box", "server", `{"address": "10.0.0.1", "become": {"password": {"secret": "box-sudo", "key": "value"}}}`)
			if tt.kind == "Job" {
				target = e.object("Job", "backup", `{"host": "box/server"}`)
			}
			if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
				return tx.SetGranted(t.Context(), target.Object.Metadata.UID, tt.granted)
			}); err != nil {
				t.Fatal(err)
			}
			run := e.sudo(target, "of-the-box", runOptions{})
			e.awaitPhase(run, kinds.PhaseAwaitingInput)
			e.approveAll(run)
			if tt.reason == "" {
				e.wantSucceeded(run, true)
				return
			}
			if c := e.awaitFinal(run); c.Status.Phase != kinds.PhaseFailed || c.Status.Error == nil || c.Status.Error.Reason != tt.reason {
				t.Errorf("run = %s %+v, want Failed %s", c.Status.Phase, c.Status.Error, tt.reason)
			}
		})
	}
}

func TestTheBecomePasswordIsRefusedToRunsOfOtherPlacesOrWithoutRoot(t *testing.T) {
	e := newRootEnv(t, "")
	e.secret("server-sudo", "from-the-secret")
	e.object("Box", "server", `{"address": "10.0.0.1", "become": {"password": {"secret": "server-sudo", "key": "value"}}}`)
	e.object("Box", "elsewhere", box)
	ref := map[string]any{"secret": "server-sudo", "key": "value"}
	// A Run without root on the Box.
	peek := e.submit(e.object("Box", "server-copy", `{"address": "10.0.0.1", "become": {"password": {"secret": "server-sudo", "key": "value"}}}`),
		"peek", runOptions{inputs: map[string]any{"do": "secret", "refs": []any{ref}}})
	c := e.awaitFinal(peek)
	if c.Status.Error == nil || c.Status.Error.Reason != run.ReasonPrivilegeSecret || c.Status.Error.Code != int(jsonrpc.CodeDenied) {
		t.Errorf("a Run without root resolved the become.password: %+v", c.Status.Error)
	}
	// A root Job whose host is another Box, which refers to the Box with
	// the password through another field.
	j := e.object("Job", "backup", `{"host": "box/elsewhere", "other": "box/server"}`)
	root := e.submit(j, "sudo", runOptions{inputs: map[string]any{"do": "secret", "refs": []any{ref}}})
	e.give(root, "pw")
	c = e.awaitFinal(root)
	if c.Status.Error == nil || c.Status.Error.Reason != run.ReasonPrivilegeSecret || c.Status.Error.Code != int(jsonrpc.CodeDenied) {
		t.Errorf("a root Run of another place resolved the become.password: %+v", c.Status.Error)
	}
}

func TestASensitiveInputGetsNoSecretOfWhatItsTargetRefersTo(t *testing.T) {
	e := newRootEnv(t, "")
	e.secret("server-key", "the-key-of-the-server")
	e.secret("server-sudo", "from-the-secret")
	e.object("Box", "server", `{"identity": {"secret": "server-key", "key": "value"}, "become": {"password": {"secret": "server-sudo", "key": "value"}}}`)
	job := e.object("Job", "backup", `{"host": "box/server"}`)
	for action, name := range map[string]string{"peek": "server-key", "sudo": "server-sudo"} {
		ref := map[string]any{"secret": name, "key": "value"}
		// The plugin gets it for itself, and not for whoever asks for the Run.
		for want, in := range map[string]map[string]any{
			"":                            {"do": "secret", "refs": []any{ref}},
			run.ReasonSecretNotReferenced: {"do": "secret", "secret": ref, "refs": []any{[]any{"secret"}}},
		} {
			asked := e.submit(job, action, runOptions{inputs: in})
			if action == "sudo" {
				e.awaitPhase(asked, kinds.PhaseAwaitingInput)
				e.approveAll(asked)
			}
			c := e.awaitFinal(asked)
			got := ""
			if c.Status.Error != nil {
				got = c.Status.Error.Reason
			}
			if got != want {
				t.Errorf("%s with %v = %s %+v, want the reason %q", action, in, c.Status.Phase, c.Status.Error, want)
			}
		}
	}
}

func TestADamagedBecomePasswordFailsTheRunWithAReason(t *testing.T) {
	e := newRootEnv(t, "")
	uid := e.secret("server-sudo", "from-the-secret").Object.Metadata.UID
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		return tx.SetSealedSecretValue(t.Context(), uid, kinds.DefaultSecretKey, []byte("not a sealed value"), false)
	})
	if err != nil {
		t.Fatal(err)
	}
	b := e.object("Box", "server", `{"address": "10.0.0.1", "become": {"password": {"secret": "server-sudo", "key": "value"}}}`)
	name := e.sudo(b, "from-the-secret", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	e.approveAll(name)
	c := e.awaitFinal(name)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error == nil || c.Status.Error.Reason != run.ReasonSecretValueUnreadable {
		t.Errorf("phase %s, error %+v, want Failed with %s", c.Status.Phase, c.Status.Error, run.ReasonSecretValueUnreadable)
	}
}

func TestARootRunWhosePluginIsKilledSaysItsProgramMayStillRun(t *testing.T) {
	e := newRootEnvWith(t, "", execSetup{config: map[string]any{"ignoreCancel": true}, cancelGrace: 300 * time.Millisecond})
	file := filepath.Join(t.TempDir(), "never")
	name := e.submit(e.object("Tool", "t", `{}`), "sudo", runOptions{inputs: map[string]any{"do": "wait", "file": file}})
	e.give(name, "pw")
	awaitFile(t, file+".started")
	e.invoker.Cancel(t.Context(), name)
	// The log says so, and so does the question: though the action is idempotent, it
	// does not run again beside that program.
	c := e.awaitUnknown(name)
	const says = "the Run ran as root, which may still run"
	if log := e.logText(name); !strings.Contains(log, says) {
		t.Errorf("log = %q, want it to say that the program that ran as root may still run", log)
	}
	if in := e.unknownInput(c); c.Status.Attempt != 1 || !strings.Contains(in.Spec.Prompt, says) {
		t.Errorf("attempt %d asks %q, want the first one to ask about that program", c.Status.Attempt, in.Spec.Prompt)
	}
}

// awaitUnknown waits until the Run named name asks what it did, and returns it.
func (e *rootEnv) awaitUnknown(name string) run.Created {
	e.t.Helper()
	return e.await(name, "asking what it did", func(s run.State) bool { return s.Awaiting == run.AwaitingUnknown })
}

// unknownInput returns the Input that asks what the Run c did.
func (e *rootEnv) unknownInput(c run.Created) run.Input {
	e.t.Helper()
	var in run.Input
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		var err error
		in, err = run.GetInput(e.t.Context(), tx, c.Status.Obligations[0].Input)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return in
}

func TestOnlyARunThatWritesAsRootIsNotRunAgainByItselfOnceItsOutcomeIsUnknown(t *testing.T) {
	// The root file makes peek, which only reads, one of root.
	e := newRootEnv(t, "traits:\n  - { kind: Tool, action: peek, set: { privilege: root } }\n")
	crash := func() runOptions {
		return runOptions{inputs: map[string]any{"do": "crash", "untilAttempt": 2}}
	}
	for _, action := range []string{"sudo", "peek"} {
		name := e.submit(e.object("Tool", action, `{}`), action, crash())
		e.give(name, "pw")
		if action == "peek" {
			c := e.await(name, "Succeeded", func(s run.State) bool {
				e.clock.add(time.Second)
				return s.Phase == kinds.PhaseSucceeded
			})
			if c.Status.Attempt != 2 {
				t.Errorf("a read as root ended at attempt %d, want 2", c.Status.Attempt)
			}
			continue
		}
		c := e.awaitUnknown(name)
		if in := e.unknownInput(c); c.Status.Attempt != 1 || !strings.Contains(in.Spec.Prompt, "may still run") {
			t.Errorf("attempt %d asks %q, want the first one to say that a program may still run", c.Status.Attempt, in.Spec.Prompt)
		}
	}
}

func TestARunThatWritesAsRootAsksWhatItDidAfterTheKernelStopped(t *testing.T) {
	e := newRootEnv(t, "")
	name := e.submit(e.object("Tool", "t", `{}`), "sudo", runOptions{inputs: map[string]any{"do": "hang"}})
	e.give(name, "pw")
	e.awaitPhase(name, kinds.PhaseRunning)
	// The kernel dies with the plugin.
	inst, err := e.plugins.Get(t.Context(), "machines")
	if err != nil {
		t.Fatal(err)
	}
	inst.Kill("the kernel dies")
	<-inst.Gone()
	e.stop()
	e.restart()
	if c := e.awaitUnknown(name); c.Status.Attempt != 1 || e.unknownInput(c).Status.Phase != kinds.InputPending {
		t.Errorf("run = %+v, want its first attempt to ask what it did", c.Status)
	}
}

func TestANonRootRunIsGivenNoPassword(t *testing.T) {
	e := newRootEnv(t, "")
	name := e.submit(e.object("Tool", "t", `{}`), "peek", runOptions{inputs: map[string]any{"do": "sudo", "force": true}})
	c := e.awaitFinal(name)
	if c.Status.Error == nil || c.Status.Error.Reason != run.ReasonPrivilegeNotGiven || c.Status.Error.Code != int(jsonrpc.CodeDenied) {
		t.Errorf("error = %+v, want PrivilegeNotGiven", c.Status.Error)
	}
}

func TestNopasswdOfThePlaceAsksForNoPassword(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", `{"address": "10.0.0.1", "become": {"nopasswd": true}}`)
	name := e.sudo(b, "", runOptions{inputs: map[string]any{"asks": false}})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(name) {
		t.Fatal("a Box with become.nopasswd asks for a password")
	}
	e.approveAll(name)
	c := e.wantSucceeded(name, false)
	if p, _ := c.Status.Outputs["privilege"].(map[string]any); p["password"] != false {
		t.Errorf("privilege = %v, want password false", c.Status.Outputs["privilege"])
	}

	// The same Box without nopasswd asks.
	asks := e.sudo(e.object("Box", "plain", box), "pw", runOptions{})
	e.awaitPhase(asks, kinds.PhaseAwaitingInput)
	if !e.hasPasswordInput(asks) {
		t.Error("a Box without become.nopasswd asks for no password")
	}
}

func TestAFalseNopasswdClaimFailsWithoutAPassword(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", `{"address": "10.0.0.1", "become": {"nopasswd": true}}`)
	name := e.sudo(b, "pw", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	e.approveAll(name)
	c := e.awaitFinal(name)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != "SudoPasswordRequired" {
		t.Errorf("run is %s with %+v, want Failed SudoPasswordRequired", c.Status.Phase, c.Status.Error)
	}
}

func TestSudoNopasswdOfTheUserAsksForNoPasswordThere(t *testing.T) {
	e := newRootEnv(t, "")
	e.settings.Nopasswd = []string{"local", "box/server"}
	local := e.sudo(e.object("Tool", "t", `{}`), "", runOptions{inputs: map[string]any{"asks": false}})
	e.awaitPhase(local, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(local) {
		t.Error("local, listed in sudo.nopasswd, asks for a password")
	}
	e.approveAll(local)
	e.wantSucceeded(local, false)
	onBox := e.sudo(e.object("Box", "server", box), "", runOptions{inputs: map[string]any{"asks": false}})
	e.awaitPhase(onBox, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(onBox) {
		t.Error("box/server, listed in sudo.nopasswd, asks for a password")
	}
}

func TestACacheOfZeroAsksForThePasswordEveryRun(t *testing.T) {
	e := newRootEnv(t, "")
	e.settings.Cache = 0
	b := e.object("Box", "server", box)
	for range 2 {
		name := e.sudo(b, "pw", runOptions{})
		e.awaitPhase(name, kinds.PhaseAwaitingInput)
		if !e.hasPasswordInput(name) {
			t.Fatal("a Run uses a cache of 0")
		}
		e.give(name, "pw")
		e.wantSucceeded(name, true)
	}
	if n := e.invoker.Passwords().Cached(); n != 0 {
		t.Errorf("the cache holds %d passwords, want none", n)
	}
}

func TestNoSudoCacheNeitherTakesNorFillsTheCache(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	first := e.sudo(b, "pw", runOptions{noSudoCache: true})
	e.give(first, "pw")
	e.wantSucceeded(first, true)
	if n := e.invoker.Passwords().Cached(); n != 0 {
		t.Errorf("--no-sudo-cache filled the cache: %d", n)
	}
	second := e.sudo(b, "pw", runOptions{})
	e.give(second, "pw")
	e.wantSucceeded(second, true)
	third := e.sudo(b, "pw", runOptions{noSudoCache: true})
	e.awaitPhase(third, kinds.PhaseAwaitingInput)
	if !e.hasPasswordInput(third) {
		t.Error("--no-sudo-cache took the password from the cache")
	}
}

func TestAWrongPasswordIsNotCached(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	wrong := e.sudo(b, "right", runOptions{})
	e.give(wrong, "wrong")
	c := e.awaitFinal(wrong)
	if c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != "SudoPasswordWrong" {
		t.Fatalf("run is %s with %+v, want Failed", c.Status.Phase, c.Status.Error)
	}
	next := e.sudo(b, "right", runOptions{})
	e.awaitPhase(next, kinds.PhaseAwaitingInput)
	if !e.hasPasswordInput(next) {
		t.Error("a wrong password went into the cache")
	}
}

func TestAPasswordTheRunNeverResolvedIsNotCached(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	// The plugin reports sudo accepted the password without asking for it,
	// so sudo cannot have seen it.
	first := e.sudo(b, "", runOptions{inputs: map[string]any{"acceptOnly": true}})
	e.give(first, "typo")
	c := e.wantSucceeded(first, false)
	if got := c.Status.Outputs["refused"]; got != run.ReasonPasswordNotResolved {
		t.Errorf("privilege/accepted without secret/resolve = %v, want %s", got, run.ReasonPasswordNotResolved)
	}
	next := e.sudo(b, "right", runOptions{})
	e.awaitPhase(next, kinds.PhaseAwaitingInput)
	if !e.hasPasswordInput(next) {
		t.Error("a password the Run never resolved went into the cache")
	}
}

func TestARejectedApprovalDropsThePassword(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	name := e.sudo(b, "pw", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	// The password is typed first, then the approval is rejected.
	pw := e.passwordInput(name)
	if err := e.answer(pw, principal.User("budi"), "typed-then-rejected"); err != nil {
		t.Fatal(err)
	}
	for _, in := range e.inputs(name) {
		if in.Spec.Type == kinds.InputApproval {
			if err := e.answer(in, principal.User("budi"), kinds.AnswerReject); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.executor.Submit(name)
	c := e.awaitFinal(name)
	if c.Status.Phase != kinds.PhaseDenied {
		t.Fatalf("run is %s, want Denied", c.Status.Phase)
	}
	if e.ran(name) {
		t.Error("a rejected Run was invoked")
	}
	pwNow, _ := e.inputAt(name, 1)
	if pwNow.Status.Phase != kinds.InputStale {
		t.Errorf("the password Input is %s, want Stale", pwNow.Status.Phase)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(e.invoker.Passwords().Held()) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the kernel still holds %v", e.invoker.Passwords().Held())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAnAgentNeverAnswersThePassword(t *testing.T) {
	e := newRootEnv(t, "")
	name := e.sudo(e.object("Box", "server", box), "pw", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	err := e.answer(e.passwordInput(name), principal.Agent("budi"), "pw")
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != run.ReasonAgentAnswer {
		t.Errorf("an agent answered the password: %v", err)
	}
}

func TestThePasswordIsAnsweredOnlyAtTheCLI(t *testing.T) {
	e := newRootEnv(t, "")
	name := e.sudo(e.object("Box", "server", box), "pw", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	input := e.passwordInput(name).Record.Object.Metadata.Name
	err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := run.Answer(t.Context(), tx, run.AnswerRequest{
			Input: input, By: principal.User("budi"), Surface: principal.MCP,
			Value: "pw", Owner: "budi", Passwords: e.invoker.Passwords(), Now: time.Now(),
		})
		return err
	})
	if re, ok := errors.AsType[*run.Error](err); !ok || re.Reason != run.ReasonSecretAnswerSurface {
		t.Errorf("a password was answered through MCP: %v", err)
	}
}

// agentRoot frees an agent of the owner from the approval of root actions.
const agentRoot = "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: agent-root }\n" +
	"spec:\n  match: { principals: [\"agent:budi\"], traits: { privilege: [root] } }\n  decision: allow\n"

func TestAnAgentAllowedRootRunDoesNotUseTheCacheWithoutTheOwner(t *testing.T) {
	e := newRootEnv(t, agentRoot)
	b := e.object("Box", "server", box)
	owner := e.sudo(b, "pw", runOptions{})
	e.give(owner, "pw")
	e.wantSucceeded(owner, true)

	// The allow frees the agent of the approval, but not of the password:
	// the cache holds one, yet the owner must type it.
	agent := e.sudo(b, "pw", runOptions{agent: true})
	e.awaitPhase(agent, kinds.PhaseAwaitingInput)
	ins := e.inputs(agent)
	if len(ins) != 1 || ins[0].Spec.Purpose != kinds.PurposePrivilege {
		t.Fatalf("inputs = %+v, want only the password", ins)
	}
	if err := e.answer(ins[0], principal.User("budi"), "pw"); err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(agent)
	e.wantSucceeded(agent, true)
}

func TestAnAgentRootRunConfirmedByTheOwnerUsesTheCache(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	owner := e.sudo(b, "pw", runOptions{})
	e.give(owner, "pw")
	e.wantSucceeded(owner, true)
	agent := e.sudo(b, "pw", runOptions{agent: true})
	e.awaitPhase(agent, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(agent) {
		t.Fatal("an agent Run that the owner confirms asks for the password")
	}
	e.approveAll(agent)
	e.wantSucceeded(agent, true)
}

// answerAs answers, on a server, the Input in as the user by.
func (e *rootEnv) answerAs(in run.Input, by, value string) {
	e.t.Helper()
	err := e.store.Tx(e.t.Context(), func(tx *store.Tx) error {
		_, err := run.Answer(e.t.Context(), tx, run.AnswerRequest{
			Input: in.Record.Object.Metadata.Name, By: principal.User(by), Surface: principal.CLI, Value: value,
			Passwords: e.invoker.Passwords(), Now: time.Now(), Shared: true, Groups: []string{"owner"},
		})
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.executor.Submit(in.Spec.RunRef)
}

func TestThePasswordOfOneUserNeverServesTheRunOfAnotherOnAServer(t *testing.T) {
	e := newRootEnv(t, "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: root }\nspec:\n  match: { traits: { privilege: [root] } }\n  decision: allow\n")
	e.settings.Owner = ""
	b := e.object("Box", "server", box)
	ask := func(user, password string) string {
		t.Helper()
		name := e.sudo(b, password, runOptions{user: user})
		e.awaitPhase(name, kinds.PhaseAwaitingInput)
		return name
	}
	first := ask("budi", "of budi")
	e.answerAs(e.passwordInput(first), "budi", "of budi")
	e.wantSucceeded(first, true)
	// The cache holds that of budi for budi alone.
	siti := ask("siti", "of ani")
	// It is cached for who typed it, not for who asked for the Run.
	e.answerAs(e.passwordInput(siti), "ani", "of ani")
	e.wantSucceeded(siti, true)
	last := ask("siti", "of siti")
	e.answerAs(e.passwordInput(last), "siti", "of siti")
	e.wantSucceeded(last, true)
	for _, user := range []string{"budi", "siti", "ani"} {
		name := e.sudo(b, "of "+user, runOptions{user: user})
		e.wantSucceeded(name, true)
		if e.hasPasswordInput(name) {
			t.Errorf("a second Run of %s asks for the password", user)
		}
	}
}

func TestAnAgentUsesTheCacheOnAServerOnlyOnceItsUserApproved(t *testing.T) {
	for approver, asks := range map[string]bool{"budi": false, "siti": true} {
		t.Run(approver, func(t *testing.T) {
			e := newRootEnv(t, "")
			b := e.object("Box", "server", box)
			first := e.sudo(b, "pw", runOptions{})
			e.give(first, "pw")
			e.wantSucceeded(first, true)
			e.settings.Owner = ""
			agent := e.sudo(b, "pw", runOptions{agent: true})
			e.awaitPhase(agent, kinds.PhaseAwaitingInput)
			in, _ := e.inputAt(agent, 0)
			e.answerAs(in, approver, kinds.AnswerApprove)
			if asks {
				e.await(agent, "asks for the password", func(run.State) bool { return e.hasPasswordInput(agent) })
				e.answerAs(e.passwordInput(agent), "siti", "pw")
			}
			e.wantSucceeded(agent, true)
			if got := e.hasPasswordInput(agent); got != asks {
				t.Errorf("asks for the password: %t, want %t", got, asks)
			}
		})
	}
}

func TestARunThatAsksForItsPasswordLaterKeepsItsApprovedPlan(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	first := e.sudo(b, "pw", runOptions{})
	e.give(first, "pw")
	e.wantSucceeded(first, true)
	e.settings.Owner = ""
	file := filepath.Join(t.TempDir(), "plan")
	if err := os.WriteFile(file, []byte(savedPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	name := e.submit(b, "rehearse", runOptions{agent: true, inputs: map[string]any{"do": "savedplan", "file": file}})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	in, _ := e.inputAt(name, 0)
	e.answerAs(in, "siti", kinds.AnswerApprove)
	e.await(name, "asks for the password", func(run.State) bool { return e.hasPasswordInput(name) })
	e.answerAs(e.passwordInput(name), "siti", "pw")
	c := e.awaitPhase(name, kinds.PhaseSucceeded)
	if want := run.ApprovedPlanDigest(in.Spec.Plan); want == "" || c.Status.Outputs["digest"] != want {
		t.Errorf("approvedPlan = %v, want %s", c.Status.Outputs["digest"], want)
	}
}

func TestAnAgentAllowedRootRunOnANopasswdBoxRunsWithoutTheOwner(t *testing.T) {
	e := newRootEnv(t, agentRoot)
	b := e.object("Box", "server", `{"address": "10.0.0.1", "become": {"nopasswd": true}}`)
	name := e.sudo(b, "", runOptions{agent: true, inputs: map[string]any{"asks": false}})
	e.wantSucceeded(name, false)
	if ins := e.inputs(name); len(ins) != 0 {
		t.Errorf("inputs = %+v, want none", ins)
	}
}

func TestARestartedKernelAsksForThePasswordAgain(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	name := e.sudo(b, "pw", runOptions{})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	old := e.passwordInput(name)
	// The kernel stops while the Run waits, and a new one takes it up.
	e.stop()
	e.restart()
	deadline := time.Now().Add(5 * time.Second)
	for {
		in, _ := e.inputAt(name, 1)
		if in.Status.Phase == kinds.InputStale {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the old Input is %s, want Stale", in.Status.Phase)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := e.answer(old, principal.User("budi"), "pw"); err == nil {
		t.Error("the Input of the previous kernel was answered")
	}
	e.give(name, "pw")
	e.wantSucceeded(name, true)
}

func TestARunWhoseCachedPasswordIsGoneAsksAgainBeforeItsInvoke(t *testing.T) {
	e := newRootEnv(t, "")
	b := e.object("Box", "server", box)
	first := e.sudo(b, "pw", runOptions{})
	e.give(first, "pw")
	e.wantSucceeded(first, true)
	second := e.sudo(b, "pw", runOptions{})
	e.awaitPhase(second, kinds.PhaseAwaitingInput)
	if e.hasPasswordInput(second) {
		t.Fatal("the second Run asks for the password")
	}
	// The cache expires before the owner approves.
	e.clock.add(kinds.DefaultPrivilegeCache + time.Second)
	e.approveAll(second)
	e.await(second, "waiting for its password", func(s run.State) bool {
		return s.Phase == kinds.PhaseAwaitingInput && s.Awaiting == run.AwaitingPassword
	})
	if err := e.answer(e.passwordInput(second), principal.User("budi"), "pw"); err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(second)
	e.wantSucceeded(second, true)
}

func TestADryRunOfARootActionAsksForNoPassword(t *testing.T) {
	e := newRootEnv(t, "")
	name := e.submit(e.object("Box", "server", box), "sudo", runOptions{dryRun: true, inputs: map[string]any{"do": "sudo"}})
	e.awaitFinal(name)
	if e.hasPasswordInput(name) {
		t.Error("a dry run asks for a password")
	}
}

// put stores an object of kind named name with spec, written as JSON, and
// returns its record.
func (e *rootEnv) put(kind, name, spec string) store.Record {
	e.t.Helper()
	obj := kerneltest.Object(e.t, e.ws.Catalog, kind, name, spec)
	ctx := e.t.Context()
	var rec store.Record
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		var err error
		rec, err = tx.Create(ctx, store.Record{Object: obj, Owners: kerneltest.RootOwned(obj)}, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
		if err != nil {
			return err
		}
		return e.rerender(ctx, tx, &rec)
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// respec gives the object of kind named name the spec, written as JSON,
// and keeps its UID.
func (e *rootEnv) respec(kind, name, spec string) {
	e.t.Helper()
	ctx := e.t.Context()
	err := e.store.Tx(ctx, func(tx *store.Tx) error {
		obj := kerneltest.Object(e.t, e.ws.Catalog, kind, name, spec)
		rec, err := tx.Get(ctx, obj.Key())
		if err != nil {
			return err
		}
		rec.Object.Spec = obj.Spec
		return e.write(ctx, tx, &rec, &store.Author{Principal: "user:budi", FieldManager: render.FieldManagerRootFiles})
	})
	if err != nil {
		e.t.Fatal(err)
	}
}

// secret stores the Secret name with value under its key value, and
// returns its record.
func (e *rootEnv) secret(name, value string) store.Record {
	e.t.Helper()
	rec := e.put("up1x.dev/Secret", name, "{}")
	err := e.secrets.Set(e.t.Context(), secret.SetRequest{
		Secret: object.Key{Name: name}, Key: kinds.DefaultSecretKey, Value: secret.NewValue([]byte(value)),
		Principal: principal.User("budi"), Surface: principal.CLI,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// logText returns the stored log of the Run named name.
func (e *rootEnv) logText(name string) string {
	e.t.Helper()
	entries, _, err := e.store.ReadLog(e.t.Context(), e.get(name).Record.Object.Metadata.UID, 0, 100, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var b strings.Builder
	for _, en := range entries {
		b.Write(en.Data)
	}
	return b.String()
}

func TestOnlyAnApprovedRootRunAsksForTheInstanceThatKeepsRoot(t *testing.T) {
	e := newRootEnv(t, "")
	tool := e.object("Tool", "t", `{}`)
	succeed := map[string]any{"do": "succeed"}
	wantRoots := func(what string, want int) {
		t.Helper()
		if got := e.routes.roots(); got != want {
			t.Fatalf("after %s, the instance that keeps root was asked for %d times, want %d", what, got, want)
		}
	}
	e.awaitPhase(e.submit(tool, "peek", runOptions{inputs: succeed}), kinds.PhaseSucceeded)
	wantRoots("a Run with privilege user", 0)
	// Nobody approves a dry run, nor the plan an approval is about, so
	// neither runs code of the plugin as root.
	e.awaitPhase(e.submit(tool, "rehearse", runOptions{dryRun: true, inputs: succeed}), kinds.PhaseSucceeded)
	wantRoots("the dry run of a root action", 0)
	name := e.submit(tool, "rehearse", runOptions{inputs: succeed})
	e.awaitPhase(name, kinds.PhaseAwaitingInput)
	ins := e.inputs(name)
	if len(ins) == 0 || ins[0].Spec.Type != kinds.InputApproval || ins[0].Spec.Plan["changes"] == nil {
		t.Fatalf("inputs = %+v, want an approval with the plan of the plugin", ins)
	}
	wantRoots("the plan of an approval", 0)
	e.give(name, "pw")
	e.awaitPhase(name, kinds.PhaseSucceeded)
	wantRoots("the approved Run", 1)
}

func TestAPrivilegeDropThatFailsAdvisesOnlyWhatHelps(t *testing.T) {
	e := newRootEnv(t, "")
	tool := e.object("Tool", "t", `{}`)
	e.routes.mu.Lock()
	e.routes.refuse = &plugin.DropError{Plugin: "machines", RunAs: "gone", Err: errors.New("no such user")}
	e.routes.mu.Unlock()
	const raise = "give the action privilege: root"
	for _, tc := range []struct {
		name, action string
		dryRun       bool
		raises       bool
	}{
		{name: "an action with privilege user", action: "peek", raises: true},
		{name: "the dry run of a root action", action: "rehearse", dryRun: true},
		{name: "the plan of a root action", action: "rehearse"},
	} {
		c := e.awaitPhase(e.submit(tool, tc.action, runOptions{dryRun: tc.dryRun, inputs: map[string]any{"do": "succeed"}}), kinds.PhaseFailed)
		msg := c.Status.Error.Message
		if c.Status.Error.Reason != run.ReasonPrivilegeDropFailed || !strings.Contains(msg, "fix runAs in the user configuration") {
			t.Errorf("%s: error = %+v, want it to say to fix runAs", tc.name, c.Status.Error)
		}
		if strings.Contains(msg, raise) != tc.raises {
			t.Errorf("%s: message %q; it says to %s: %t, want %t", tc.name, msg, raise, !tc.raises, tc.raises)
		}
	}
}
