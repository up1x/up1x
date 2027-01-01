package apply_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/internal/kerneltest"
	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
	"github.com/up1x/up1x/kernel/value"
)

const (
	dbPassword    = "hunter2-of-the-db"
	otherPassword = "hunter2-of-another"
	typedPassword = "hunter2-that-was-typed"
	vaultPassword = "hunter2-of-the-vault"
)

// takesPassword are the inputs of an action that takes a password.
const takesPassword = "      inputs: { type: object, properties: { do: { type: string, default: succeed }, note: {}, password: { type: string, x-up1x-sensitive: true } } }\n"

// reading is the with of a step whose program gets from, a template, as the secret input, and
// prints it. It gives the digest of what it got.
func reading(from string) string {
	return `with: { do: secret, secret: "` + from + `", refs: [[secret]], lines: ["it is {v}, or {b64}"], outputs: { text: "{sum}" } }`
}

// digestOf is what a step with the with of reading gives for val.
func digestOf(val string) string {
	sum := sha256.Sum256([]byte(val))
	return hex.EncodeToString(sum[:])
}

// passwordFiles are jobFiles whose Job refers to a Secret in password, and to the one of root
// in root. The action notify of a Node takes one secret and secrets by name. The Job has the
// child in, a Team with the password of the Job, whose action tell takes a password, and whose guess
// names a Secret that nothing gave it.
func passwordFiles(actions string) map[string]string {
	const ref = "{ type: object, x-up1x-ref: { kind: up1x.dev/Secret } }"
	files := jobFiles("password: "+ref+", root: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-privilege-secret: true }, note: {}, file: { type: string }",
		"    - { id: in, template: { apiVersion: svc.example.com/v1, kind: Team, spec: { password: \"${self.spec.password}\" } } }\n", actions)
	files["pkgs/svc/defs/node.yaml"] = strings.Replace(files["pkgs/svc/defs/node.yaml"], "args: {",
		"secret: { type: string, x-up1x-sensitive: true }, secrets: { type: object, additionalProperties: { type: object, x-up1x-ref: { kind: up1x.dev/Secret }, x-up1x-sensitive: true } }, refs: {}, lines: {}, args: {", 1)
	files["pkgs/svc/defs/team.yaml"] = strings.TrimSuffix(composedKind("Team", "teams", "password: "+ref, ""), "  compose:\n") +
		"  actions:\n    - name: tell\n" + takesPassword +
		"      steps: [{ name: it, target: node/box, action: notify, " + reading("${inputs.password}") + " }]\n      outputs: { got: \"${steps.it.outputs.text}\" }\n" +
		"    - { name: own, steps: [{ name: it, target: node/box, action: notify, " + reading("${self.spec.password}") + " }], outputs: { got: \"${steps.it.outputs.text}\" } }\n" +
		"    - { name: guess, steps: [{ name: guess, target: node/box, action: notify, " + reading("${{'secret': 'node-box-token', 'key': 'value'}}") + " }] }\n"
	return files
}

// newPasswordEnv is an lcEnv of files with the Secrets db, other and vaulted, whose value the
// Vault main keeps, the Node box, and the Job shop with spec.
func newPasswordEnv(t *testing.T, files map[string]string, spec string) (*lcEnv, object.Object) {
	t.Helper()
	files["pkgs/svc/defs/vault.yaml"] = "apiVersion: up1x.dev/v1alpha1\nkind: Definition\nmetadata: { name: vaults.svc.example.com }\nspec:\n" +
		"  group: svc.example.com\n  names: { kind: Vault, plural: vaults, singular: vault }\n  owner: { plugin: svc }\n  implements: [{ interface: secretsource.up1x.dev/v1 }]\n" +
		"  versions: [{ name: v1, served: true, storage: true, schema: { spec: { type: object, properties: { test: { type: object } } }, status: { type: object } } }]\n" +
		"  actions:\n    - name: resolve\n      inputs: { type: object, required: [secret, key], properties: { secret: { type: string }, key: { type: string } } }\n" +
		"      outputs: { type: object, required: [value], properties: { value: { type: string } } }\n" +
		"      traits: { effect: read, reversibility: reversible, idempotent: true, privilege: user, runsPrograms: false }\n"
	files["pkgs/svc/up1x-package.yaml"] = strings.Replace(files["pkgs/svc/up1x-package.yaml"], "Node]", "Node, Vault]", 1)
	e := newLifecycleEnvWith(t, files)
	kept := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(kept, []byte(vaultPassword), 0o600); err != nil {
		t.Fatal(err)
	}
	job := e.object("Job", "shop", spec)
	objs := []object.Object{e.object("Vault", "main", `{"test": {"do": "source", "file": "`+kept+`"}}`), e.object("Node", "box", `{}`)}
	for name, spec := range map[string]string{"db": `{}`, "other": `{}`, "vaulted": `{"keys": ["value"], "source": {"ref": "vault/main"}}`} {
		objs = append(objs, object.Object{APIVersion: kinds.APIVersion, Kind: kinds.Secret, Metadata: object.Meta{Name: name}, Spec: kerneltest.Map(t, spec)})
	}
	e.apply(objs...)
	if err := e.store.Tx(t.Context(), func(tx *store.Tx) error {
		vault, err := tx.Get(t.Context(), objs[0].Key())
		if err != nil {
			return err
		}
		vault.Object.Status = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
		_, err = tx.Update(t.Context(), vault, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.setSecret("db", dbPassword)
	e.setSecret("other", otherPassword)
	e.apply(job)
	return e, job
}

const dbRef = `{"secret": "db", "key": "value"}`

// wantNowhere checks that nothing that the kernel stored holds one of the passwords: neither
// the files of the store, nor its audit log, nor the log of any Run.
func (e *lcEnv) wantNowhere() {
	e.t.Helper()
	var all bytes.Buffer
	if err := e.store.ExportAudit(e.t.Context(), &all, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	for _, name := range []string{"store.db", "store.db-wal"} {
		data, err := os.ReadFile(filepath.Join(e.store.Workspace(), name))
		if err != nil {
			e.t.Fatal(err)
		}
		all.Write(data)
	}
	for _, kind := range []string{kinds.Run, kinds.Input} {
		page, err := e.store.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kind})
		if err != nil {
			e.t.Fatal(err)
		}
		for _, rec := range page.Items {
			doc, err := json.Marshal(rec.Object)
			if err != nil {
				e.t.Fatal(err)
			}
			all.Write(doc)
			if kind == kinds.Run {
				all.WriteString(e.logOf(rec.Object.Metadata.UID))
			}
		}
	}
	if !strings.Contains(all.String(), "shop") {
		e.t.Error("what is stored does not name shop, so this reads the wrong files")
	}
	for _, val := range []string{dbPassword, otherPassword, typedPassword, vaultPassword} {
		if strings.Contains(all.String(), val) {
			e.t.Errorf("what is stored holds the password %q", val)
		}
	}
}

// logOf returns the log of the Run whose UID is uid.
func (e *lcEnv) logOf(uid string) string {
	e.t.Helper()
	entries, _, err := e.store.ReadLog(e.t.Context(), uid, 0, 100, 1<<20)
	if err != nil {
		e.t.Fatal(err)
	}
	var out strings.Builder
	for _, l := range entries {
		out.Write(l.Data)
	}
	return out.String()
}

// temporary returns the names of the Secrets that the kernel keeps for Runs.
func (e *lcEnv) temporary() []string {
	e.t.Helper()
	page, err := e.store.List(e.t.Context(), store.ListOptions{APIVersion: kinds.APIVersion, Kind: kinds.Secret})
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, rec := range page.Items {
		if rec.Object.Metadata.Labels[run.LabelRun] != "" {
			out = append(out, rec.Object.Metadata.Name)
		}
	}
	return out
}

// resolves returns what the audit log says of each call of secret/resolve by a reference.
func (e *lcEnv) resolves() []store.AuditSecretResolve {
	e.t.Helper()
	var b bytes.Buffer
	if err := e.store.ExportAudit(e.t.Context(), &b, store.AuditFilter{}); err != nil {
		e.t.Fatal(err)
	}
	var out []store.AuditSecretResolve
	for line := range bytes.Lines(b.Bytes()) {
		var a store.AuditEntry
		if err := value.Unmarshal(line, &a); err != nil {
			e.t.Fatal(err)
		}
		if a.SecretResolve != nil {
			out = append(out, *a.SecretResolve)
		}
	}
	return out
}

func TestAStepGetsAPasswordThatNothingShows(t *testing.T) {
	t.Parallel()
	const typed = `{"password": "` + typedPassword + `"}`
	// Each step prints what it got, and gives the next one what is left of it to print again.
	step := func(from string) string {
		return "      steps:\n        - { name: it, target: node/box, action: notify, " + reading(from) + " }\n" +
			"        - { name: shown, target: node/box, action: notify, with: { do: secret, secret: \"" + from + "\", refs: [[secret]], outputs: { text: \"it is {v}\" } } }\n" +
			"        - { name: again, target: node/box, action: notify, with: { outputs: { text: \"${steps.shown.outputs.text}\" } } }\n" +
			"      outputs: { got: \"${steps.it.outputs.text}\", shown: \"${steps.again.outputs.text}\" }\n"
	}
	inner := func(action, with string) string {
		return "      steps: [{ name: inner, target: compose/in, action: " + action + with + " }]\n      outputs: { got: \"${steps.inner.outputs.got}\" }\n"
	}
	object := func(kind, name string) *store.AuditTarget {
		return &store.AuditTarget{APIVersion: "svc.example.com/v1", Kind: kind, Name: name}
	}
	for name, tt := range map[string]struct {
		steps, ref, inputs, want string
		// via is where the reference was found, or nil for the Run that was asked for.
		via *store.AuditTarget
	}{
		"of the spec of its object":                    {step("${self.spec.password}"), dbRef, `{}`, dbPassword, object("Job", "shop")},
		"that a secret source keeps":                   {step("${self.spec.password}"), `{"secret": "vaulted", "key": "value"}`, `{}`, vaultPassword, object("Job", "shop")},
		"that was typed":                               {step("${inputs.password}"), dbRef, typed, typedPassword, nil},
		"that was typed, through another kind":         {inner("tell", ", with: { password: \"${inputs.password}\" }"), dbRef, typed, typedPassword, nil},
		"of the spec, through another kind":            {inner("tell", ", with: { password: \"${self.spec.password}\" }"), dbRef, `{}`, dbPassword, object("Team", "shop-in")},
		"of the spec of the object of an inner action": {inner("own", ""), dbRef, `{}`, dbPassword, object("Team", "shop-in")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, job := newPasswordEnv(t, passwordFiles("    - name: go\n"+takesPassword+tt.steps), `{"password": `+tt.ref+`}`)
			c := e.runWith(job, "go", tt.inputs)
			if c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["got"] != digestOf(tt.want) {
				t.Fatalf("go = %s %+v after %s with %v, want the program to get the password", c.Status.Phase, c.Status.Error, stepsRun(c), c.Status.Outputs)
			}
			if shown := c.Status.Outputs["shown"]; shown != nil && shown != "it is ***" {
				t.Errorf("what the last step prints = %v, want the password masked", shown)
			}
			at := e.childRuns(c.Record.Object.Metadata.Name)[0]
			for strings.Contains(tt.steps, "compose/in") && at.Spec.Target.Kind == "Team" {
				at = e.childRuns(at.Record.Object.Metadata.Name)[0]
			}
			if log := e.logOf(at.Record.Object.Metadata.UID); log != "it is ***, or ***\n" {
				t.Errorf("log = %q, want the password masked", log)
			}
			e.wantNowhere()
			if left := e.temporary(); len(left) != 0 {
				t.Errorf("temporary Secrets = %v once the Run ended, want none", left)
			}
			via := tt.via
			if via == nil {
				via = &store.AuditTarget{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: c.Record.Object.Metadata.Name}
			}
			field := map[bool]string{true: "/spec/inputs/password", false: "/password"}[tt.via == nil]
			for _, r := range e.resolves() {
				if diff := cmp.Diff(via, r.Via); diff != "" || r.ViaField != "/spec/inputs/secret" || r.Field != field {
					t.Errorf("the audit log says %+v, found at %s (-want +got):\n%s", r, field, diff)
				}
			}
			if len(e.resolves()) == 0 {
				t.Error("the audit log says of no value that it was given")
			}
		})
	}
}

func TestTheApprovalOfStepsShowsNoPassword(t *testing.T) {
	t.Parallel()
	files := passwordFiles("    - name: go\n" + takesPassword + "      steps:\n" +
		"        - { name: spec, target: node/box, action: notify, " + reading("${self.spec.password}") + " }\n" +
		"        - { name: typed, target: compose/in, action: tell, with: { password: \"${inputs.password}\" } }\n" +
		"        - { name: many, target: node/box, action: notify, with: { do: secret, secrets: { A: \"${self.spec.password}\" }, refs: [[secrets, A]], outputs: { text: \"{sum}\" } } }\n" +
		"      outputs: { many: \"${steps.many.outputs.text}\" }\n")
	files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: look }\nspec:\n" +
		"  match: { kinds: [svc.example.com/Node], actions: [notify] }\n  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
	e, job := newPasswordEnv(t, files, `{"password": `+dbRef+`}`)
	name, err := e.tryRequestWith(job, "go", map[string]any{"password": typedPassword})
	if err != nil {
		t.Fatal(err)
	}
	e.executor.Submit(name)
	e.awaiting(name)
	plan, err := json.Marshal(e.plan(name))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(plan), `"secret":{"key":"value","secret":"db"}`); n != 1 || strings.Contains(string(plan), "hunter2") {
		t.Errorf("the approval holds %s, want the reference of the step spec", plan)
	}
	e.approve(name)
	if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["many"] != digestOf(dbPassword) {
		t.Errorf("go = %s %+v after %s with %v, want it to succeed", c.Status.Phase, c.Status.Error, stepsRun(c), c.Status.Outputs)
	}
	e.wantNowhere()
}

func TestAPasswordGoesToNoInputThatIsNotMarkedForOne(t *testing.T) {
	t.Parallel()
	const actions = "    - name: go\n" + takesPassword + "      steps: [{ name: first, target: node/box, action: notify }, { name: it, target: node/box, action: notify, with: { "
	for name, tt := range map[string]struct{ with, inputs, at string }{
		"of the spec":          {`outputs: { text: "${self.spec.password}" }`, `{}`, "/outputs/text"},
		"of the spec, in args": {`refs: [x, "${self.spec.password}"]`, `{}`, "/refs/1"},
		"with the whole spec":  {`refs: ["${self.spec}"]`, `{}`, "/refs/0/password"},
		"that was typed":       {`refs: ["${inputs.password}"]`, `{"password": "` + typedPassword + `"}`, "/refs/0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, job := newPasswordEnv(t, passwordFiles(actions+tt.with+" } }]\n"), `{"password": `+dbRef+`}`)
			c := e.runWith(job, "go", tt.inputs)
			if c.Status.Phase != kinds.PhaseFailed || stepsRun(c) != "" || c.Status.Error.Reason != run.ReasonInvalidInputs ||
				!strings.Contains(c.Status.Error.Message, "step it: with: "+tt.at+" ") {
				t.Errorf("go = %s %+v after %q, want it refused before the first step", c.Status.Phase, c.Status.Error, stepsRun(c))
			}
		})
	}
}

func TestAStepGetsNoOtherPassword(t *testing.T) {
	t.Parallel()
	const secrets = "    - name: go\n" + takesPassword + "      steps: [{ name: it, target: node/box, action: notify, with: { do: secret, secrets: { A: "
	const end = " }, refs: [[secrets, A]], outputs: { text: \"{v}\" } } }]\n"
	const spec = `"password": ` + dbRef
	for name, tt := range map[string]struct{ actions, spec, inputs, reason string }{
		"that the kind names itself": {secrets + "{ secret: other, key: value }" + end, spec, `{}`, run.ReasonSecretNotReferenced},
		"that the caller names": {
			secrets + "\"${inputs.password}\"" + end, spec, `{"password": {"secret": "other", "key": "value"}}`, run.ReasonSecretNotReferenced,
		},
		"that the caller names, through another kind": {
			"    - name: go\n" + takesPassword + "      steps: [{ name: it, target: compose/in, action: tell, with: { password: \"${inputs.password}\" } }]\n",
			spec, `{"password": {"secret": "other", "key": "value"}}`, run.ReasonSecretNotReferenced,
		},
		"in a field that refers to no Secret": {
			secrets + "\"${self.spec.note}\"" + end, spec + `, "note": {"secret": "other", "key": "value"}`, `{}`, run.ReasonSecretNotReferenced,
		},
		"another key of the same Secret": {secrets + "{ secret: db, key: more }" + end, spec, `{}`, run.ReasonSecretNotReferenced},
		"of root":                        {secrets + "\"${self.spec.root}\"" + end, spec + `, "root": {"secret": "other", "key": "value"}`, `{}`, run.ReasonPrivilegeSecret},
		"of its object that it did not get": {
			"    - { name: go, inputs: { type: object, properties: { do: {}, note: {} } }, steps: [{ name: it, target: db/spy, action: up }] }\n",
			spec, `{}`, run.ReasonSecretNotReferenced,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, job := newPasswordEnv(t, passwordFiles(tt.actions), `{`+tt.spec+`}`)
			// The first converge of the Db asks for the Secret too, and is refused.
			for _, n := range e.apply(e.object("Db", "spy", `{"test": {"do": "secret", "refs": [`+dbRef+`]}}`)).Runs {
				e.settled(n)
			}
			c := e.runWith(job, "go", tt.inputs)
			if c.Status.Phase != kinds.PhaseFailed {
				t.Fatalf("go = %s with %v, want Failed", c.Status.Phase, c.Status.Outputs)
			}
			for len(c.Status.Calls) > 0 {
				c = e.run(c.Status.Calls[0].Run)
			}
			if c.Status.Error == nil || c.Status.Error.Reason != tt.reason {
				t.Errorf("the step = %s %+v, want %s", c.Status.Phase, c.Status.Error, tt.reason)
			}
			for _, r := range e.resolves() {
				if r.Refused == "" {
					t.Errorf("the audit log says that %+v was given", r)
				}
			}
			e.wantNowhere()
		})
	}
}

func TestAStepGetsNoPasswordThatWasTypedForAnotherRun(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	e, job := newPasswordEnv(t, passwordFiles("    - name: go\n      concurrency: none\n"+takesPassword+
		"      steps: [{ name: hold, target: node/box, action: notify, with: { do: \"${inputs.do}\", file: \"${self.spec.file}\" } }, { name: it, target: node/box, action: notify, "+reading("${inputs.password}")+" }]\n      outputs: { got: \"${steps.it.outputs.text}\" }\n"),
		`{"file": "`+file+`", "password": `+dbRef+`}`)
	name := e.begin(job, map[string]any{"do": "wait", "password": typedPassword}, file)
	kept := e.temporary()
	if len(kept) != 1 {
		t.Fatalf("temporary Secrets = %v while the Run runs, want one", kept)
	}
	// One of another kind, and another Run of the same action, name the Secret of the first.
	thief := e.object("Team", "thief", `{}`)
	e.converge(thief)
	for action, target := range map[string]object.Object{"tell": thief, "go": job} {
		c := e.runWith(target, action, `{"password": {"secret": "`+kept[0]+`", "key": "value"}}`)
		last := e.childRuns(c.Record.Object.Metadata.Name)
		if it := last[len(last)-1]; c.Status.Phase != kinds.PhaseFailed || it.Status.Error == nil || it.Status.Error.Reason != run.ReasonSecretNotReferenced {
			t.Errorf("%s of %s = %s, its step %+v; want %s", action, target.Kind, c.Status.Phase, it.Status.Error, run.ReasonSecretNotReferenced)
		}
	}
	touch(t, file)
	if c := e.settled(name); c.Status.Outputs["got"] != digestOf(typedPassword) {
		t.Errorf("go = %s %+v, want its own step to get the password", c.Status.Phase, c.Status.Error)
	}
	e.wantNowhere()
}

func TestFinallyStillGetsThePassword(t *testing.T) {
	t.Parallel()
	actions := func(from string) string {
		return "    - name: go\n" + takesPassword + "      steps:\n" +
			"        - { name: hold, target: node/box, action: notify, with: { do: \"${inputs.do}\", file: \"${self.spec.file}\" } }\n" +
			"        - { name: next, target: node/box, action: notify, " + reading(from) + " }\n" +
			"      finally: [{ name: undo, target: node/box, action: notify, " + reading(from) + " }, { name: inner, target: compose/in, action: tell, with: { password: \"" + from + "\" } }]\n"
	}
	other := func(e *lcEnv, _, file string) {
		e.saves(`{"file": "` + file + `", "password": {"secret": "other", "key": "value"}}`)
	}
	for name, tt := range map[string]struct {
		from, want, do string
		meanwhile      func(e *lcEnv, name, file string)
		phase          kinds.Phase
	}{
		"of the spec once a step failed":             {"${self.spec.password}", dbPassword, "fail", nil, kinds.PhaseFailed},
		"of the spec that was judged":                {"${self.spec.password}", dbPassword, "wait", other, kinds.PhaseFailed},
		"that was typed, after the spec changed":     {"${inputs.password}", typedPassword, "wait", other, kinds.PhaseFailed},
		"that was typed, after a step failed":        {"${inputs.password}", typedPassword, "fail", nil, kinds.PhaseFailed},
		"that was typed, once the Run was cancelled": {"${inputs.password}", typedPassword, "wait", func(e *lcEnv, name, _ string) { e.cancel(name) }, kinds.PhaseCancelled},
		"that was typed, after the kernel died": {"${inputs.password}", typedPassword, "wait", func(e *lcEnv, name, _ string) {
			e.dies()
			e.markCancelled(name, false)
			e.restart()
			hold := e.childRuns(name)[0].Record.Object.Metadata.Name
			e.eventually("the step to await a person", func() bool { return run.StateOf(e.run(hold).Status).Awaiting == run.AwaitingUnknown })
			if err := e.answer(hold, kinds.AnswerAssumeFailed); err != nil {
				e.t.Fatal(err)
			}
		}, kinds.PhaseFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "go")
			e, job := newPasswordEnv(t, passwordFiles(actions(tt.from)), `{"file": "`+file+`", "password": `+dbRef+`}`)
			in := map[string]any{"do": tt.do, "password": typedPassword}
			var name string
			if tt.do == "wait" {
				name = e.begin(job, in, file)
			} else {
				var err error
				if name, err = e.tryRequestWith(job, "go", in); err != nil {
					t.Fatal(err)
				}
				e.executor.Submit(name)
			}
			if tt.meanwhile != nil {
				tt.meanwhile(e, name, file)
			}
			touch(t, file)
			c := e.settled(name)
			if c.Status.Phase != tt.phase {
				t.Errorf("go = %s %+v after %s, want %s", c.Status.Phase, c.Status.Error, stepsRun(c), tt.phase)
			}
			got := map[string]any{}
			for _, rc := range c.Status.Calls {
				got[rc.ID] = cmpOr(e.run(rc.Run).Status.Outputs["text"], e.run(rc.Run).Status.Outputs["got"])
			}
			if got["undo"] != digestOf(tt.want) || got["inner"] != digestOf(tt.want) {
				t.Errorf("finally got %v, want the password", got)
			}
			if left := e.temporary(); len(left) != 0 {
				t.Errorf("temporary Secrets = %v once the Run ended, want none", left)
			}
			e.wantNowhere()
		})
	}
}

// cmpOr returns the first of vs that is not nil.
func cmpOr(vs ...any) any {
	if i := slices.IndexFunc(vs, func(v any) bool { return v != nil }); i >= 0 {
		return vs[i]
	}
	return nil
}

func TestWhatAStepGaveIsKeptAsAPasswordOnceItIsOne(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "go")
	e, job := newPasswordEnv(t, passwordFiles("    - name: go\n      steps:\n"+
		"        - { name: make, target: node/box, action: notify, with: { outputs: { text: made-by-a-step } } }\n"+
		"        - { name: hold, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\", secret: \"${steps.make.outputs.text}\" } }\n"+
		"        - { name: it, target: node/box, action: notify, "+reading("${steps.make.outputs.text}")+" }\n      outputs: { got: \"${steps.it.outputs.text}\" }\n"), `{"file": "`+file+`", "password": `+dbRef+`}`)
	name := e.begin(job, nil, file)
	hold := e.childRuns(name)[1]
	if ref, _ := hold.Spec.Inputs["secret"].(map[string]any); len(e.temporary()) != 1 || ref["secret"] != e.temporary()[0] {
		t.Errorf("the step holds %v with the temporary Secrets %v, want a reference to its own", hold.Spec.Inputs["secret"], e.temporary())
	}
	touch(t, file)
	if c := e.settled(name); c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["got"] != digestOf("made-by-a-step") {
		t.Errorf("go = %s %+v after %s with %v, want the program to get it", c.Status.Phase, c.Status.Error, stepsRun(c), c.Status.Outputs)
	}
	if left := e.temporary(); len(left) != 0 {
		t.Errorf("temporary Secrets = %v once the Run ended, want none", left)
	}
}

// tokenFiles are passwordFiles of a Job that converges by make, with schema.status status, whose
// step gives the password of the Job as the secret output token of the Node, and as text what
// its spec says. The outputs of the action are outputs.
func tokenFiles(status, outputs string) map[string]string {
	files := passwordFiles("    - name: make\n" + takesPassword + "      steps:\n" +
		"        - { name: one, target: node/box, action: notify, with: { do: secret, secret: \"${self.spec.password}\", refs: [[secret]], outputs: { token: \"{v}\", text: \"${self.spec.note}\" } } }\n" +
		"      outputs: " + outputs + "\n")
	files["pkgs/svc/defs/node.yaml"] = strings.Replace(files["pkgs/svc/defs/node.yaml"], "outputs: { type: object, properties: { ", "outputs: { type: object, properties: { token: { type: string, x-up1x-sensitive: true }, ", 1)
	job := strings.Replace(files["pkgs/svc/defs/job.yaml"], "  owner: { compose: true }\n", "  owner: { compose: true }\n  lifecycle: { converge: make }\n", 1)
	if status != "" {
		job = strings.Replace(job, "schema: { spec:", "schema: { status: "+status+", spec:", 1)
	}
	files["pkgs/svc/defs/job.yaml"] = job
	return files
}

// convergedJob returns the last converge of job once it settled.
func (e *lcEnv) convergedJob(job object.Object) run.Created {
	e.t.Helper()
	runs := e.runs(job, run.LifecycleConverge)
	return e.settled(runs[len(runs)-1].Record.Object.Metadata.Name)
}

// wantKept checks that the output ref refers to the Secret name, which holds val.
func (e *lcEnv) wantKept(ref any, name, val string) {
	e.t.Helper()
	if diff := cmp.Diff(map[string]any{"secret": name, "key": "value"}, ref); diff != "" {
		e.t.Errorf("the output (-want +got):\n%s", diff)
		return
	}
	got, err := e.secrets().Read(e.t.Context(), object.Key{Name: name}, "value")
	if err != nil || string(got.Bytes()) != val {
		e.t.Errorf("Secret %s holds %d bytes, %v; want the value that the step gave", name, got.Len(), err)
	}
}

func TestASecretThatAStepGivesIsKeptForTheObjectThatHasTheStep(t *testing.T) {
	t.Parallel()
	e, job := newPasswordEnv(t, tokenFiles("", "{ token: \"${steps.one.outputs.token}\", same: \"${self.spec.password}\", none: \"${steps.one.outputs.token == '' ? steps.one.outputs.token : ''}\" }"), `{"note": "a", "password": `+dbRef+`}`)
	c := e.convergedJob(job)
	if c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("make = %s %+v", c.Status.Phase, c.Status.Error)
	}
	rec, _ := e.lookup(job)
	outputs, _ := rec.Object.Status["outputs"].(map[string]any)
	if diff := cmp.Diff(map[string]any{"token": c.Status.Outputs["token"], "same": map[string]any{"secret": "db", "key": "value"}, "none": ""}, outputs); diff != "" {
		t.Errorf("status.outputs (-want +got):\n%s", diff)
	}
	// Another Run of the same action changes the Secret of the Node, and not that of the Job.
	e.runWith(e.object("Node", "box", `{}`), "notify", `{"outputs": {"token": "of-another-run"}}`)
	e.wantKept(outputs["token"], "job-shop-token", dbPassword)
	app := e.object("App", "web", `{"token": "${refs['job/shop'].status.outputs.token}", "test": {"do": "secret", "refs": ["${refs['job/shop'].status.outputs.token}"], "lines": ["it is {v}"]}}`)
	if c := e.oneRun(app); c.Status.Phase != kinds.PhaseSucceeded || e.logOf(c.Record.Object.Metadata.UID) != "it is ***\n" {
		t.Errorf("the App that reads it = %s %+v, and logged %q; want it to get the value", c.Status.Phase, c.Status.Error, e.logOf(c.Record.Object.Metadata.UID))
	}
	e.wantNowhere()
}

func TestAnOutputThatTheStatusMarksIsKeptInASecret(t *testing.T) {
	t.Parallel()
	e, job := newPasswordEnv(t, tokenFiles("{ type: object, properties: { text: { type: string, x-up1x-sensitive: true } } }", "{ text: \"${steps.one.outputs.text}\" }"), `{"password": `+dbRef+`, "note": "made-by-a-program"}`)
	if c := e.convergedJob(job); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("make = %s %+v", c.Status.Phase, c.Status.Error)
	}
	rec, _ := e.lookup(job)
	outputs, _ := rec.Object.Status["outputs"].(map[string]any)
	e.wantKept(outputs["text"], "job-shop-text", "made-by-a-program")
}

func TestASecretInputThatAnActionGivesOutlivesItsRun(t *testing.T) {
	t.Parallel()
	e, job := newPasswordEnv(t, passwordFiles("    - { name: go, inputs: { type: object, properties: { password: { type: string, x-up1x-sensitive: true } } }, steps: [{ target: node/box, action: notify }], outputs: { password: \"${inputs.password}\" } }\n"), `{"password": `+dbRef+`}`)
	c := e.runWith(job, "go", `{"password": "`+typedPassword+`"}`)
	if c.Status.Phase != kinds.PhaseSucceeded || len(e.temporary()) != 0 {
		t.Fatalf("go = %s %+v, and left %v", c.Status.Phase, c.Status.Error, e.temporary())
	}
	e.wantKept(c.Status.Outputs["password"], "job-shop-password", typedPassword)
	e.wantNowhere()
}

func TestAnOutputThatIsNotMarkedTakesNoSecret(t *testing.T) {
	t.Parallel()
	for name, outputs := range map[string]string{
		"in a list":             "{ all: [\"${steps.one.outputs.token}\"] }",
		"of the object, hidden": "{ all: \"${[self.spec.password]}\" }",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, job := newPasswordEnv(t, tokenFiles("", outputs), `{"note": "a", "password": `+dbRef+`}`)
			const want = "outputs: output /all/0 holds a reference to a Secret, which only one that is marked x-up1x-sensitive takes; the steps that succeeded: [one]"
			if c := e.convergedJob(job); c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Message != want {
				t.Errorf("make = %s %+v, want Failed: %s", c.Status.Phase, c.Status.Error, want)
			}
			e.wantNowhere()
		})
	}
}

func TestAServerGivesAStepOnlyThePasswordsGrantedToItsObject(t *testing.T) {
	t.Parallel()
	files := passwordFiles("    - { name: go, steps: [{ name: it, target: node/box, action: notify, " + reading("${self.spec.password}") + " }], outputs: { got: \"${steps.it.outputs.text}\" } }\n" +
		"    - { name: in, steps: [{ name: inner, target: compose/in, action: own }], outputs: { got: \"${steps.inner.outputs.got}\" } }\n" +
		"    - { name: late, steps: [{ name: hold, target: node/box, action: notify, with: { do: wait, file: \"${self.spec.file}\" } }], finally: [{ name: undo, target: node/box, action: notify, " + reading("${self.spec.password}") + " }] }\n")
	e := newGrantEnvWith(t, files, `{"kinds": ["svc.example.com/Db"], "verbs": ["apply", "run"]}`, `{"kinds": ["svc.example.com/Job"], "verbs": ["run"]}`, readSvc, useOwn)
	src := func(name string) object.Object {
		return e.object("Db", "src", `{"test": {"do": "status", "status": {"outputs": {"name": "`+name+`"}}}}`)
	}
	job := e.object("Job", "shop", `{"password": {"secret": "${refs[\"db/src\"].status.outputs.name}", "key": "value"}}`)
	e.must(siti, src("dev-key"), e.object("Node", "box", `{}`))
	e.must(siti, job)
	ends := func(action, reason, got string) {
		t.Helper()
		name, err := e.tryRequestBy(budi, job, action, nil)
		if err != nil {
			t.Fatal(err)
		}
		e.executor.Submit(name)
		c := e.settled(name)
		if got != "" {
			if c.Status.Outputs["got"] != digestOf(got) {
				t.Errorf("%s = %s %+v, want the password", action, c.Status.Phase, c.Status.Error)
			}
			return
		}
		for len(c.Status.Calls) > 0 {
			c = e.run(c.Status.Calls[0].Run)
		}
		wantRun(t, c, reason)
	}
	// The right to run the action is enough: who may use the Secret put it there.
	ends("go", "", "the value of dev")
	ends("in", "", "the value of dev")
	// budi, who may not use prod-key, has the Job name it.
	e.must(budi, src("prod-key"))
	e.eventually("the Job to name the other Secret", func() bool {
		rec, _ := e.lookup(job)
		ref, _ := rec.Effective["password"].(map[string]any)
		return ref["secret"] == "prod-key"
	})
	ends("go", run.ReasonSecretNotGranted, "")
	ends("in", run.ReasonSecretNotGranted, "")
	if given, _ := e.given("prod-key"); given != 0 {
		t.Fatalf("the value was given %d times, want never", given)
	}
	// Once an owner sends it as it is, it is given.
	e.must(siti, job)
	ends("go", "", "the value of prod")

	// What finally reads of the spec that was judged is granted no more once the object
	// does not name it any more.
	file := filepath.Join(t.TempDir(), "go")
	e.must(siti, e.object("Job", "shop", `{"file": "`+file+`", "password": `+prodRef+`}`))
	name := e.request(job, "late")
	e.eventually("the step to run", func() bool { return exists(file + ".started") })
	e.must(siti, e.object("Job", "shop", `{"file": "`+file+`", "password": {"secret": "dev-key", "key": "value"}}`))
	touch(t, file)
	last := e.settled(name).Status.Calls
	wantRun(t, e.run(last[len(last)-1].Run), run.ReasonSecretNotGranted)
}
