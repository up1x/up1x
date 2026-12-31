package apply_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/up1x/up1x/kernel/kinds"
	"github.com/up1x/up1x/kernel/object"
	"github.com/up1x/up1x/kernel/run"
	"github.com/up1x/up1x/kernel/store"
)

// givesToken returns files, those of passwordFiles or tokenFiles, with a Node whose action notify gives the
// secret outputs token and other, and as said what its caller says, of any type.
func givesToken(files map[string]string) map[string]string {
	const secret = "{ type: string, x-up1x-sensitive: true }, "
	more := "other: " + secret + "said: {}, "
	if !strings.Contains(files["pkgs/svc/defs/node.yaml"], "token: ") {
		more += "token: " + secret
	}
	files["pkgs/svc/defs/node.yaml"] = strings.Replace(files["pkgs/svc/defs/node.yaml"], "outputs: { type: object, properties: { ", "outputs: { type: object, properties: { "+more, 1)
	return files
}

// login is a step that gives the password db of the Job as its secret output token.
const login = "        - { name: login, target: node/box, action: notify, with: { do: secret, secret: \"${self.spec.password}\", refs: [[secret]], lines: [\"got {v}\"], outputs: { token: \"{v}\" } } }\n"

const token = "${steps.login.outputs.token}"

// push is the step push whose program gets from, a template, among its secrets, and prints it.
func push(from string) string {
	return "        - { name: push, target: node/box, action: notify, with: { do: secret, secrets: { TOKEN: \"" + from + "\" }, refs: [[secrets, TOKEN]], lines: [\"it is {v}\"], outputs: { text: \"{sum}\" } } }\n"
}

// stepNamed returns the child Run of the step name of the Run named parent.
func (e *lcEnv) stepNamed(parent, name string) run.Created {
	e.t.Helper()
	for _, c := range e.childRuns(parent) {
		if c.Record.Object.Metadata.Labels[run.LabelStep] == name {
			return c
		}
	}
	e.t.Fatalf("run %s has no step %s", parent, name)
	return run.Created{}
}

func TestAStepGetsTheSecretThatOneBeforeItGave(t *testing.T) {
	t.Parallel()
	const got = "      outputs: { got: \"${steps.push.outputs.text}\" }\n"
	const tell = "        - { name: push, target: compose/in, action: tell, with: { password: \"" + token + "\" } }\n"
	for name, tt := range map[string]struct {
		steps string
		// in are the steps on the way to the one that gets it, and after what the audit log
		// says of its input.
		in []string
	}{
		"the next one":           {"      steps:\n" + login + push(token) + got, []string{"push"}},
		"one of finally":         {"      steps:\n" + login + "      finally:\n" + push(token), []string{"push"}},
		"one of another kind":    {"      steps:\n" + login + tell + "      outputs: { got: \"${steps.push.outputs.got}\" }\n", []string{"push", "it"}},
		"one of it, in finally":  {"      steps:\n" + login + "      finally:\n" + tell, []string{"push", "it"}},
		"one after a failed one": {"      steps:\n" + login + "        - { target: node/box, action: notify, with: { do: fail } }\n      finally:\n" + push(token), []string{"push"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := givesToken(passwordFiles("    - name: go\n" + tt.steps))
			files["up1x.yaml"] += "---\napiVersion: up1x.dev/v1alpha1\nkind: Policy\nmetadata: { name: look }\nspec:\n" +
				"  match: { kinds: [svc.example.com/Node], actions: [notify] }\n  decision: require\n  require: { input: { type: approval, from: [group:owner] } }\n"
			e, job := newPasswordEnv(t, files, `{"password": `+dbRef+`}`)
			run := e.request(job, "go")
			e.approve(run)
			c := e.settled(run)
			want := kinds.PhaseSucceeded
			if strings.Contains(tt.steps, "do: fail") {
				want = kinds.PhaseFailed
			}
			at := c
			for _, step := range tt.in {
				at = e.stepNamed(at.Record.Object.Metadata.Name, step)
			}
			if c.Status.Phase != want || at.Status.Outputs["text"] != digestOf(dbPassword) {
				t.Fatalf("go = %s %+v after %s, and the step %+v %v; want its program to get the token", c.Status.Phase, c.Status.Error, stepsRun(c), at.Status.Error, at.Status.Outputs)
			}
			if log := e.logOf(at.Record.Object.Metadata.UID); !strings.HasPrefix(log, "it is ***") {
				t.Errorf("log = %q, want the token masked", log)
			}
			e.wantNowhere()
			by := e.stepNamed(run, "login")
			var found []store.AuditSecretResolve
			for _, r := range e.resolves() {
				if r.Secret == "node-box-token" {
					found = append(found, r)
				}
			}
			field := map[bool]string{true: "/spec/inputs/secrets/TOKEN", false: "/spec/inputs/secret"}[len(tt.in) == 1]
			if diff := cmp.Diff([]store.AuditSecretResolve{{
				Secret: "node-box-token", Key: "value", ViaField: field, Field: "/status/outputs/token",
				Via: &store.AuditTarget{APIVersion: kinds.APIVersion, Kind: kinds.Run, Name: by.Record.Object.Metadata.Name},
			}}, found); diff != "" {
				t.Errorf("the audit log (-want +got):\n%s", diff)
			}
		})
	}
}

func TestAStepGetsNoSecretThatAProgramNames(t *testing.T) {
	t.Parallel()
	const named = "{ secret: other, key: value }"
	for name, tt := range map[string]struct{ steps, last string }{
		"in an output without a mark":  {push("${steps.names.outputs.said}"), "push"},
		"inside one":                   {push("${steps.names.outputs.said.deep[0]}"), "push"},
		"passed on to an action of it": {"        - { name: push, target: compose/in, action: tell, with: { password: \"${steps.names.outputs.said}\" } }\n", "it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			said := named
			if strings.Contains(tt.steps, "deep") {
				said = "{ deep: [" + named + "] }"
			}
			e, job := newPasswordEnv(t, givesToken(passwordFiles("    - name: go\n      steps:\n"+
				"        - { name: names, target: node/box, action: notify, with: { outputs: { said: "+said+" } } }\n"+tt.steps)), `{"password": `+dbRef+`}`)
			e.wantRefused(e.runWith(job, "go", `{}`), tt.last, run.ReasonSecretNotReferenced)
		})
	}
}

// wantRefused checks that the Run c failed as its last step, or the last one of that in turn,
// which is named last, asked for a Secret that it may not have, for reason, and got no other.
func (e *lcEnv) wantRefused(c run.Created, last, reason string) {
	e.t.Helper()
	phase := c.Status.Phase
	for len(c.Status.Calls) > 0 {
		c = e.run(c.Status.Calls[len(c.Status.Calls)-1].Run)
	}
	if phase != kinds.PhaseFailed || c.Status.Error == nil || c.Status.Error.Reason != reason || c.Record.Object.Metadata.Labels[run.LabelStep] != last {
		e.t.Errorf("the Run = %s, and its step %s = %s %+v with %v; want %s of %s", phase, c.Record.Object.Metadata.Labels[run.LabelStep], c.Status.Phase, c.Status.Error, c.Status.Outputs, reason, last)
	}
	if log := e.logOf(c.Record.Object.Metadata.UID); log != "" {
		e.t.Errorf("the program wrote %q, want it not to go on", log)
	}
	refused := e.resolves()
	if n := len(refused); n == 0 || refused[n-1].Refused != reason {
		e.t.Errorf("the audit log says %+v, want the last one refused for %s", refused, reason)
	}
	e.wantNowhere()
}

func TestTheSecretOfAStepGoesToNoInputWithoutAMark(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct{ with, at string }{
		"in a list":      {`refs: [x, "` + token + `"]`, "/refs/1"},
		"in an object":   {`outputs: { said: { deep: "` + token + `" } }`, "/outputs/said/deep"},
		"with all of it": {`refs: ["${steps.login.outputs}"]`, "/refs/0/token"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, job := newPasswordEnv(t, givesToken(passwordFiles("    - name: go\n      steps:\n"+login+
				"        - { name: push, target: node/box, action: notify, with: { "+tt.with+" } }\n")), `{"password": `+dbRef+`}`)
			c := e.runWith(job, "go", `{}`)
			if c.Status.Phase != kinds.PhaseFailed || stepsRun(c) != "login Succeeded" || !strings.Contains(c.Status.Error.Message, "step push: with: "+tt.at+" holds a reference to a Secret") {
				t.Errorf("go = %s %+v after %q, want push refused before it ran", c.Status.Phase, c.Status.Error, stepsRun(c))
			}
			e.wantNowhere()
		})
	}
}

func TestAStepOfAnotherRunGetsNoSecretThatAStepGave(t *testing.T) {
	t.Parallel()
	const ref = `{"secret": "node-box-token", "key": "value"}`
	e, job := newPasswordEnv(t, givesToken(passwordFiles("    - name: go\n      steps:\n"+login+push(token)+
		"    - name: guess\n      steps:\n"+push("${{'secret': 'node-box-token', 'key': 'value'}}")+
		"    - name: asked\n"+takesPassword+"      steps:\n"+push("${inputs.password}")+
		// The Run that has the step does not pass it on to what it runs, which only guesses.
		"    - name: beside\n      steps:\n"+login+"        - { name: in, target: compose/in, action: guess }\n")), `{"password": `+dbRef+`}`)
	if c := e.runWith(job, "go", `{}`); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("go = %s %+v", c.Status.Phase, c.Status.Error)
	}
	e.wantRefused(e.runWith(job, "guess", `{}`), "push", run.ReasonSecretNotReferenced)
	e.wantRefused(e.runWith(job, "asked", `{"password": `+ref+`}`), "push", run.ReasonSecretNotReferenced)
	e.wantRefused(e.runWith(e.object("Team", "shop-in", `{}`), "tell", `{"password": `+ref+`}`), "it", run.ReasonSecretNotReferenced)
	e.wantRefused(e.runWith(job, "beside", `{}`), "guess", run.ReasonSecretNotReferenced)
}

func TestARetryGetsTheSecretOfAStepThatItReuses(t *testing.T) {
	t.Parallel()
	tries := filepath.Join(t.TempDir(), "tries")
	e, job := newPasswordEnv(t, givesToken(passwordFiles("    - name: go\n      steps:\n"+login+
		"        - { name: hold, target: node/box, action: notify, with: { do: flaky, file: \"${self.spec.file}\", succeedAt: 3 } }\n"+push(token)+
		"      outputs: { got: \"${steps.push.outputs.text}\" }\n")), `{"file": "`+tries+`", "password": `+dbRef+`}`)
	c := e.runWith(job, "go", `{}`)
	if stepsRun(c) != "login Succeeded, hold Failed" {
		t.Fatalf("go = %s %+v after %s, want hold to fail", c.Status.Phase, c.Status.Error, stepsRun(c))
	}
	c = e.wantRetried(c.Record.Object.Metadata.Name, false, kinds.PhaseFailed)
	c = e.wantRetried(c.Record.Object.Metadata.Name, false, kinds.PhaseSucceeded)
	if n := len(e.childRuns(c.Record.Object.Metadata.Name)); n != 2 || c.Status.Outputs["got"] != digestOf(dbPassword) {
		t.Errorf("the retry ran %d steps and gave %v, want two, the last with the token", n, c.Status.Outputs)
	}
	e.wantNowhere()
}

func TestAServerGivesAStepWhatAnotherOneMadeWithoutTheRightToUseIt(t *testing.T) {
	t.Parallel()
	files := givesToken(passwordFiles("    - name: go\n      steps:\n" + login + push(token) + "      outputs: { got: \"${steps.push.outputs.text}\" }\n" +
		"    - name: guess\n      steps:\n" + login + push("${{'secret': 'node-box-other', 'key': 'value'}}") +
		"    - name: given\n      steps:\n        - { name: login, target: node/keys, action: notify, with: { outputs: { token: { secret: \"${self.spec.note}\", key: value } } } }\n" + push(token) + "      outputs: { got: \"${steps.push.outputs.text}\" }\n"))
	files["pkgs/svc/defs/node.yaml"] = strings.Replace(files["pkgs/svc/defs/node.yaml"], "size: { type: integer }", "size: { type: integer }, key: { type: object, x-up1x-ref: { kind: up1x.dev/Secret } }", 1)
	e := newGrantEnvWith(t, files, `{"kinds": ["svc.example.com/Db"], "verbs": ["apply", "run"]}`, `{"kinds": ["svc.example.com/Job"], "verbs": ["run"]}`, readSvc)
	src := func(name string) object.Object {
		return e.object("Db", "src", `{"test": {"do": "status", "status": {"outputs": {"name": "`+name+`"}}}}`)
	}
	job := func(name, note, password string) object.Object {
		return e.object("Job", name, `{"note": "`+note+`", "password": {"secret": "`+password+`", "key": "value"}}`)
	}
	shop, late := job("shop", "dev-key", "prod-key"), job("late", "prod-key", "dev-key")
	box, keys := e.object("Node", "box", `{}`), e.object("Node", "keys", `{"key": {"secret": "${refs[\"db/src\"].status.outputs.name}", "key": "value"}}`)
	e.must(siti, src("dev-key"), box, keys, shop, late)
	asks := func(job object.Object, action string) run.Created {
		t.Helper()
		name, err := e.tryRequestBy(budi, job, action, nil)
		if err != nil {
			t.Fatal(err)
		}
		e.executor.Submit(name)
		return e.settled(name)
	}
	if c := asks(shop, "go"); c.Status.Outputs["got"] != digestOf("the value of prod") {
		t.Errorf("go = %s %+v, want the token", c.Status.Phase, c.Status.Error)
	}
	// The kernel keeps another Secret for the same Node.
	if c := e.runWith(box, "notify", `{"outputs": {"other": "of-another-run"}}`); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("notify = %s %+v", c.Status.Phase, c.Status.Error)
	}
	e.wantRefused(asks(shop, "guess"), "push", run.ReasonSecretNotReferenced)
	// What the Node refers to itself was not made by a step, so it takes a grant to the Node.
	if c := asks(shop, "given"); c.Status.Outputs["got"] != digestOf("the value of dev") {
		t.Errorf("given = %s %+v, want what the Node was granted", c.Status.Phase, c.Status.Error)
	}
	e.must(budi, src("prod-key"))
	e.eventually("the Node to name the other Secret", func() bool {
		rec, _ := e.lookup(keys)
		data, _ := json.Marshal(rec.Effective["key"])
		return strings.Contains(string(data), "prod-key")
	})
	e.wantRefused(asks(late, "given"), "push", run.ReasonSecretNotGranted)
}

func TestAnOutputThatTheStatusMarksKeepsNoSecretThatAProgramNames(t *testing.T) {
	t.Parallel()
	files := givesToken(tokenFiles("{ type: object, properties: { text: { x-up1x-sensitive: true } } }", "{ text: \"${steps.names.outputs.said}\" }"))
	files["pkgs/svc/defs/job.yaml"] = strings.Replace(files["pkgs/svc/defs/job.yaml"], "      outputs: { text:",
		"        - { name: names, target: node/box, action: notify, with: { outputs: { said: { secret: node-box-other, key: value } } } }\n      outputs: { text:", 1)
	e, job := newPasswordEnv(t, files, `{"password": `+dbRef+`, "note": "a"}`)
	e.convergedJob(job)
	if c := e.runWith(e.object("Node", "box", `{}`), "notify", `{"outputs": {"other": "of-another-run"}}`); c.Status.Phase != kinds.PhaseSucceeded {
		t.Fatalf("notify = %s %+v", c.Status.Phase, c.Status.Error)
	}
	if c := e.runWith(job, "make", `{}`); c.Status.Phase != kinds.PhaseFailed || c.Status.Error.Reason != run.ReasonCallFailed {
		t.Errorf("make = %s %+v with %v, want it refused", c.Status.Phase, c.Status.Error, c.Status.Outputs)
	}
}

func TestAStepGetsWhatTheStatusOfAKindMarks(t *testing.T) {
	t.Parallel()
	files := givesToken(tokenFiles("{ type: object, properties: { text: { type: string, x-up1x-sensitive: true } } }", "{ text: \"${steps.one.outputs.text}\" }"))
	const steps = "steps: [{ name: login, target: job/shop, action: make }, { name: push, target: node/box, action: notify, with: { "
	files["pkgs/svc/defs/user.yaml"] = strings.TrimSuffix(composedKind("User", "users", "note: { type: string }", ""), "  compose:\n") + "  actions:\n" +
		"    - { name: go, " + steps + "do: secret, secrets: { TOKEN: \"${steps.login.outputs.text}\" }, refs: [[secrets, TOKEN]], outputs: { text: \"{sum}\" } } }], outputs: { got: \"${steps.push.outputs.text}\", token: \"${steps.login.outputs.text}\" } }\n" +
		"    - { name: shown, " + steps + "outputs: { text: \"${steps.login.outputs.text}\" } } }] }\n"
	e, job := newPasswordEnv(t, files, `{"password": `+dbRef+`, "note": "made-by-a-program"}`)
	e.convergedJob(job)
	user := e.object("User", "budi", `{}`)
	e.converge(user)
	c := e.runWith(user, "go", `{}`)
	if c.Status.Phase != kinds.PhaseSucceeded || c.Status.Outputs["got"] != digestOf("made-by-a-program") {
		t.Fatalf("go = %s %+v with %v, want the program to get it", c.Status.Phase, c.Status.Error, c.Status.Outputs)
	}
	e.wantKept(c.Status.Outputs["token"], "user-budi-token", "made-by-a-program")
	if c := e.runWith(user, "shown", `{}`); c.Status.Phase != kinds.PhaseFailed || !strings.Contains(c.Status.Error.Message, "step push: with: /outputs/text holds a reference to a Secret") {
		t.Errorf("shown = %s %+v, want it refused", c.Status.Phase, c.Status.Error)
	}
}
